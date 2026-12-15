package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/cloudogu/ces-importer/migration"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const podName = "ces-pvc-mount-probe"

func main() {
	namespace := flag.String("namespace", "ecosystem", "target namespace")
	basePath := flag.String("base-path", "/data", "importer doguVolumeBasePath")
	flag.Parse()
	if err := run(context.Background(), *namespace, *basePath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, namespace, basePath string) error {
	loader := clientcmd.NewDefaultClientConfigLoadingRules()
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loader, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return fmt.Errorf("read kubeconfig: %w", err)
	}
	scheme := runtime.NewScheme()
	builder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme)
	if err := builder.AddToScheme(scheme); err != nil {
		return err
	}
	resources, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return err
	}
	if err := createMountPod(ctx, resources, namespace, basePath); err != nil {
		return err
	}
	fmt.Printf("pod/%s created in namespace %s\n", podName, namespace)
	return nil
}

func createMountPod(ctx context.Context, resources client.Client, namespace, basePath string) error {
	volumes, mounts, err := migration.DiscoverTargetPVCMounts(ctx, resources, namespace, basePath, nil)
	if err != nil {
		return err
	}
	if len(volumes) == 0 {
		return fmt.Errorf("discovery selected no PVCs in namespace %q", namespace)
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: namespace},
		Spec: corev1.PodSpec{
			AutomountServiceAccountToken: ptr.To(false),
			RestartPolicy:                corev1.RestartPolicyNever,
			Volumes:                      volumes,
			Containers: []corev1.Container{{
				Name:         "probe",
				Image:        "busybox:1.37",
				Command:      []string{"sh", "-c", "while true; do sleep 3600; done"},
				VolumeMounts: mounts,
			}},
		},
	}
	if err := resources.Create(ctx, pod); err != nil {
		return fmt.Errorf("create mount pod %s/%s: %w", namespace, podName, err)
	}
	return nil
}
