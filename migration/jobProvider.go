package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path"
	"strconv"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/api/importer"
	"github.com/cloudogu/ces-importer/configuration"
	batchv1 "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const jobName = "migration-job"
const jobTTLCleanupSeconds = 60

var jobConfigPath = fmt.Sprintf("/etc/%s/config", jobName)

type volumeMounts struct {
	volumes []v1.Volume
	mounts  []v1.VolumeMount
}

func collectVolumeMounts(vmList ...volumeMounts) volumeMounts {
	var result volumeMounts

	for _, vm := range vmList {
		result.volumes = append(result.volumes, vm.volumes...)
		result.mounts = append(result.mounts, vm.mounts...)
	}

	return result
}

func createConfigVolumeMount(configMapName string) volumeMounts {
	configVolumeName := "config-volume"

	configVolume := v1.Volume{
		Name: configVolumeName,
		VolumeSource: v1.VolumeSource{
			ConfigMap: &v1.ConfigMapVolumeSource{
				LocalObjectReference: v1.LocalObjectReference{
					Name: configMapName,
				},
			},
		},
	}

	configVolumeMount := v1.VolumeMount{
		Name:      configVolumeName,
		MountPath: jobConfigPath,
		ReadOnly:  true,
	}

	return volumeMounts{
		volumes: []v1.Volume{configVolume},
		mounts:  []v1.VolumeMount{configVolumeMount},
	}
}

func createSSHPrivateKeyMount(secretName, secretDataKey, privateSSHKeyPath string) volumeMounts {
	permissions := int32(0400)
	sshVolumeName := "ssh-private-key-volume"

	secretVolume := v1.Volume{
		Name: sshVolumeName,
		VolumeSource: v1.VolumeSource{
			Secret: &v1.SecretVolumeSource{
				SecretName:  secretName,
				DefaultMode: &permissions,
				Items: []v1.KeyToPath{
					{
						Key:  secretDataKey,
						Path: path.Base(privateSSHKeyPath),
					},
				},
			},
		},
	}

	secretVolumeMount := v1.VolumeMount{
		Name:      sshVolumeName,
		MountPath: path.Dir(privateSSHKeyPath),
		ReadOnly:  true,
	}

	return volumeMounts{
		volumes: []v1.Volume{secretVolume},
		mounts:  []v1.VolumeMount{secretVolumeMount},
	}
}

// createApiTlsCaMount creates a volume mount when a custom TLS CA is configured.
func createApiTlsCaMount(cmName, caMountPath string) volumeMounts {
	if cmName == "" {
		return volumeMounts{}
	}
	optional := true
	caVolumeName := "tls-ca-volume"

	caVolume := v1.Volume{
		Name: caVolumeName,
		VolumeSource: v1.VolumeSource{
			ConfigMap: &v1.ConfigMapVolumeSource{
				LocalObjectReference: v1.LocalObjectReference{
					Name: cmName,
				},
				Optional: &optional,
			},
		},
	}

	caVolumeMount := v1.VolumeMount{
		Name:      caVolumeName,
		MountPath: caMountPath,
		ReadOnly:  true,
	}

	return volumeMounts{
		volumes: []v1.Volume{caVolume},
		mounts:  []v1.VolumeMount{caVolumeMount},
	}
}

type jobSpec struct {
	imageURL         string
	imagePullPolicy  v1.PullPolicy
	imagePullSecrets []v1.LocalObjectReference
	resources        v1.ResourceRequirements
	restartPolicy    v1.RestartPolicy
	env              []v1.EnvVar
	serviceAccount   string
	jobConfigMap     string
	hostNetwork      bool
}

type JobProviderDependencies struct {
	JobContainerConfig configuration.JobContainer
	SSHConfig          configuration.SSH
	APIConfig          configuration.API
	APIKey             string
	DoguVolumeBasePath string
	TargetResources    client.Reader
	TargetNamespace    string
}

func newJobProvider(deps JobProviderDependencies) (*jobProvider, error) {
	jSpec, err := createJobSpec(deps.JobContainerConfig, deps.APIKey)
	if err != nil {
		return nil, fmt.Errorf("failed to create specification for job: %w", err)
	}
	if deps.TargetResources == nil || deps.TargetNamespace == "" {
		return nil, fmt.Errorf("job provider requires a Kubernetes reader and target namespace")
	}

	slog.Debug("Successfully created job specification")

	return &jobProvider{
		jobSpec:            jSpec,
		sshConfig:          deps.SSHConfig,
		apiConfig:          deps.APIConfig,
		targetResources:    deps.TargetResources,
		targetNamespace:    deps.TargetNamespace,
		doguVolumeBasePath: deps.DoguVolumeBasePath,
	}, nil
}

func createJobSpec(jcCfg configuration.JobContainer, apiKey string) (jobSpec, error) {
	requirements, err := parseRequirements(jcCfg)
	if err != nil {
		return jobSpec{}, fmt.Errorf("failed to parse resource requirements: %w", err)
	}

	image, err := parseImage(jcCfg)
	if err != nil {
		return jobSpec{}, fmt.Errorf("failed to parse image: %w", err)
	}

	imagePullPolicy, err := parseImagePullPolicy(jcCfg.ImagePullPolicy)
	if err != nil {
		return jobSpec{}, fmt.Errorf("failed to parse image pull policy: %w", err)
	}

	imagePullSecrets := parseImagePullSecrets(jcCfg)

	envs := createContainerEnv(apiKey)

	return jobSpec{
		imageURL:         image,
		imagePullPolicy:  imagePullPolicy,
		imagePullSecrets: imagePullSecrets,
		resources:        requirements,
		restartPolicy:    v1.RestartPolicyNever,
		env:              envs,
		jobConfigMap:     jcCfg.JobConfigMap,
		serviceAccount:   jcCfg.JobServiceAccount,
		hostNetwork:      jcCfg.HostNetwork,
	}, nil
}

func parseRequirements(jcCfg configuration.JobContainer) (v1.ResourceRequirements, error) {
	limitCPU, err := resource.ParseQuantity(jcCfg.Resources.Limits.CPU)
	if err != nil {
		return v1.ResourceRequirements{}, fmt.Errorf("failed to parse cpu limit: %w", err)
	}

	limitMemory, err := resource.ParseQuantity(jcCfg.Resources.Limits.Memory)
	if err != nil {
		return v1.ResourceRequirements{}, fmt.Errorf("failed to parse memory limit: %w", err)
	}

	requestCPU, err := resource.ParseQuantity(jcCfg.Resources.Requests.CPU)
	if err != nil {
		return v1.ResourceRequirements{}, fmt.Errorf("failed to parse cpu request: %w", err)
	}

	requestMemory, err := resource.ParseQuantity(jcCfg.Resources.Requests.Memory)
	if err != nil {
		return v1.ResourceRequirements{}, fmt.Errorf("failed to parse memory request: %w", err)
	}

	return v1.ResourceRequirements{
		Limits: v1.ResourceList{
			v1.ResourceCPU:    limitCPU,
			v1.ResourceMemory: limitMemory,
		},
		Requests: v1.ResourceList{
			v1.ResourceCPU:    requestCPU,
			v1.ResourceMemory: requestMemory,
		},
	}, nil
}

func parseImage(jcCfg configuration.JobContainer) (string, error) {
	imageURL, err := url.Parse(path.Join(jcCfg.Image.Registry, jcCfg.Image.Repository))
	if err != nil {
		return "", fmt.Errorf("failed to parse image url: %w", err)
	}

	imageURLWithTag := fmt.Sprintf("%s:%s", imageURL, jcCfg.Image.Tag)

	return imageURLWithTag, nil
}

func parseImagePullPolicy(policy string) (v1.PullPolicy, error) {
	switch policy {
	case string(v1.PullAlways):
		return v1.PullAlways, nil
	case string(v1.PullNever):
		return v1.PullNever, nil
	case string(v1.PullIfNotPresent):
		return v1.PullIfNotPresent, nil
	default:
		return "", fmt.Errorf("invalid image pull policy: %s", policy)
	}
}

func parseImagePullSecrets(jcCfg configuration.JobContainer) []v1.LocalObjectReference {
	var result []v1.LocalObjectReference

	for _, secret := range jcCfg.ImagePullSecrets {
		result = append(result, v1.LocalObjectReference{
			Name: secret.Name,
		})
	}

	return result
}

func createContainerEnv(apiKey string) []v1.EnvVar {
	return []v1.EnvVar{
		{
			Name:  "API_KEY",
			Value: apiKey,
		},
		{
			Name:  configuration.EnvBaseConfigPathKey,
			Value: jobConfigPath,
		},
		{
			Name:  configuration.EnvImporterNamespaceKey,
			Value: os.Getenv(configuration.EnvImporterNamespaceKey),
		},
		{
			Name:  configuration.EnvTimezoneKey,
			Value: os.Getenv(configuration.EnvTimezoneKey),
		},
	}
}

type jobProvider struct {
	jobSpec
	targetResources    client.Reader
	targetNamespace    string
	sshConfig          configuration.SSH
	apiConfig          configuration.API
	doguVolumeBasePath string
}

// createImportJob builds the job with the target claims that discovery selects under opts.
func (j jobProvider) createImportJob(ctx context.Context, opts ...discovery.QueryOption) (*batchv1.Job, error) {
	slog.Debug("Creating import job")

	backoffLimit := int32(0) // Allow no retries for the job before failing the job

	jobConfigVolumeMount := createConfigVolumeMount(j.jobConfigMap)
	sshKeyVolumeMount := createSSHPrivateKeyMount(j.sshConfig.SecretName, j.sshConfig.SecretDataKey, j.sshConfig.PrivateSSHKeyPath)
	tlsCAVolumeMount := createApiTlsCaMount(j.apiConfig.TLSCertificateConfigMapName, "/etc/custom-certs/exporter")
	reservedMounts := collectVolumeMounts(jobConfigVolumeMount, sshKeyVolumeMount, tlsCAVolumeMount)

	claimMounts, inventory, err := j.discoverClaimMounts(ctx, reservedMounts.mounts, opts...)
	if err != nil {
		return nil, err
	}
	if err := importer.WaitForComponentClaims(ctx, j.targetResources, j.targetNamespace, inventory.Claims); err != nil {
		return nil, err
	}
	jobVolumeMounts := collectVolumeMounts(reservedMounts, claimMounts)

	unixTimeStr := strconv.FormatInt(time.Now().Unix(), 10)

	// Adds the trigger to change the FQDN
	jobEnvs := addFQDNChangeTriggerAsEnv(ctx, j.env)
	if plan, ok := ctx.Value(planKey{}).(*Plan); ok {
		if err := plan.bindMounts(inventory, claimMounts); err != nil {
			return nil, err
		}
		data, err := json.Marshal(plan)
		if err != nil {
			return nil, err
		}
		jobEnvs = append(jobEnvs, v1.EnvVar{Name: PlanEnv, Value: string(data)})
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("%s-%s", jobName, unixTimeStr),
			Labels: map[string]string{
				"app.kubernetes.io/name":      fmt.Sprintf("%s-%s", jobName, unixTimeStr),
				"app.kubernetes.io/instance":  fmt.Sprintf("%s-%s", jobName, unixTimeStr),
				"app.kubernetes.io/component": "job",
				"app.kubernetes.io/part-of":   "migration",
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: ptr.To(int32(jobTTLCleanupSeconds)),
			Template: v1.PodTemplateSpec{
				Spec: v1.PodSpec{
					HostNetwork: j.hostNetwork,
					Volumes:     jobVolumeMounts.volumes,
					Containers: []v1.Container{
						{
							Name:            fmt.Sprintf("%s-container", jobName),
							Image:           j.imageURL,
							Env:             jobEnvs,
							VolumeMounts:    jobVolumeMounts.mounts,
							ImagePullPolicy: j.imagePullPolicy,
						},
					},
					RestartPolicy:      j.restartPolicy,
					ServiceAccountName: j.serviceAccount,
					ImagePullSecrets:   j.imagePullSecrets,
				},
			},
		},
	}, nil
}

func addFQDNChangeTriggerAsEnv(ctx context.Context, env []v1.EnvVar) []v1.EnvVar {
	if IsFinalMigration(ctx) && TriggerFQDNChange(ctx) {
		slog.Debug("Set Trigger for fqdn change.")
		return append(env, v1.EnvVar{
			Name:  envTriggerFQDNChange,
			Value: "true",
		})
	}

	return env
}
