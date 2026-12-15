package migration

import (
	"context"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/configuration"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testTargetNamespace = "target"

func TestImportJobMountsDiscoveryClaims(t *testing.T) {
	component := &componentv1.Component{ObjectMeta: targetMetadata("database")}
	component.Spec.Name = "database"
	component.Labels = map[string]string{"k8s.cloudogu.com/stateful-component": "true"}
	workload := &appsv1.Deployment{ObjectMeta: targetMetadata("database")}
	workload.Labels = map[string]string{componentv1.ComponentNameLabelKey: "database"}
	workload.Spec.Template.Spec.Volumes = []corev1.Volume{
		targetVolume("component-data"), targetVolume("excluded-data"),
	}
	resources := newTargetReader(t,
		targetDogu("cas-resource", "official/cas"), targetPVC("cas-resource", nil),
		targetV3Dogu("database", "dogu-data-1", "dogu-data-0"),
		targetPVC("dogu-data-0", nil), targetPVC("dogu-data-1", nil),
		component, workload, targetPVC("excluded-data", nil),
		targetPVC("component-data", map[string]string{"k8s.cloudogu.com/backup-scope": "data"}),
	)
	provider := testMountJobProvider(resources, "/target-data")

	job, err := provider.createImportJob(context.Background())
	require.NoError(t, err)
	pod := job.Spec.Template.Spec
	mounts := make(map[string]corev1.VolumeMount)
	for _, mount := range pod.Containers[0].VolumeMounts {
		require.NotContains(t, mounts, mount.Name)
		mounts[mount.Name] = mount
	}

	expectedPaths := map[string]string{
		"cas-resource":   "/target-data/cas",
		"dogu-data-0":    "/target-data/dogu/database/dogu-data-0",
		"dogu-data-1":    "/target-data/dogu/database/dogu-data-1",
		"component-data": "/target-data/component/database/component-data",
	}
	require.Len(t, pod.Volumes, len(expectedPaths)+3)
	require.Len(t, mounts, len(pod.Volumes))
	for _, volume := range pod.Volumes {
		if claim := volume.PersistentVolumeClaim; claim != nil {
			mount := mounts[volume.Name]
			require.Contains(t, expectedPaths, claim.ClaimName)
			require.Equal(t, expectedPaths[claim.ClaimName], mount.MountPath)
			require.Empty(t, validation.IsDNS1123Label(volume.Name))
			require.False(t, claim.ReadOnly)
			require.False(t, mount.ReadOnly)
			delete(expectedPaths, claim.ClaimName)
		}
	}
	require.Empty(t, expectedPaths)
	require.Equal(t, "/target-data/cas", mounts["cas-data"].MountPath)
	require.Equal(t, jobConfigPath, mounts["config-volume"].MountPath)
	require.Equal(t, "/.ssh", mounts["ssh-private-key-volume"].MountPath)
	require.Equal(t, "/etc/custom-certs/exporter", mounts["tls-ca-volume"].MountPath)
	for _, name := range []string{"config-volume", "ssh-private-key-volume", "tls-ca-volume"} {
		require.True(t, mounts[name].ReadOnly)
	}
}

func TestClaimMountsAreStableWhenInventoryOrderChanges(t *testing.T) {
	inventory := discovery.Inventory{
		Owners: []discovery.Owner{{Type: discovery.OwnerDogu, Name: "database", Category: discovery.DoguV3}},
		Claims: []discovery.Claim{
			{ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "database", PVCName: "data-0"}},
			{ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "database", PVCName: "data-1"}},
		},
	}
	provider := testMountJobProvider(nil, "/data")
	first, err := provider.createClaimMounts(context.Background(), inventory, nil)
	require.NoError(t, err)
	inventory.Claims[0], inventory.Claims[1] = inventory.Claims[1], inventory.Claims[0]
	second, err := provider.createClaimMounts(context.Background(), inventory, nil)
	require.NoError(t, err)
	require.Equal(t, first, second)
}

func TestClaimMountsRejectInvalidInventory(t *testing.T) {
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: "database", Category: discovery.DoguV3}
	claim := discovery.Claim{ClaimKey: discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: "data-0"}}
	tests := []struct {
		name      string
		basePath  string
		inventory discovery.Inventory
		wantError string
	}{
		{"relative base path", "data", discovery.Inventory{Owners: []discovery.Owner{owner}, Claims: []discovery.Claim{claim}}, "invalid doguVolumeBasePath"},
		{"duplicate owner", "/data", discovery.Inventory{Owners: []discovery.Owner{owner, owner}, Claims: []discovery.Claim{claim}}, `duplicate owner dogu "database"`},
		{"duplicate PVC", "/data", discovery.Inventory{Owners: []discovery.Owner{owner}, Claims: []discovery.Claim{claim, claim}}, `duplicate PVC "data-0"`},
		{"missing owner", "/data", discovery.Inventory{Claims: []discovery.Claim{claim}}, `PVC "data-0" for dogu "database": missing or incompatible owner category`},
	}
	for _, test := range tests {
		provider := testMountJobProvider(nil, test.basePath)
		mounts, err := provider.createClaimMounts(context.Background(), test.inventory, nil)
		require.ErrorContains(t, err, test.wantError, test.name)
		require.Empty(t, mounts, test.name)
	}
}

func TestImportJobWithEmptyInventoryKeepsInfrastructureMounts(t *testing.T) {
	provider := testMountJobProvider(newTargetReader(t), "/data")
	job, err := provider.createImportJob(context.Background())
	require.NoError(t, err)
	require.Len(t, job.Spec.Template.Spec.Containers[0].VolumeMounts, 3)
	for _, volume := range job.Spec.Template.Spec.Volumes {
		require.Nil(t, volume.PersistentVolumeClaim)
	}
}

func TestClaimMountRejectsUnusableV2DoguName(t *testing.T) {
	key := discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "database", PVCName: "data-0"}
	tests := []struct {
		dogu      *doguv3.Dogu
		wantError string
	}{
		{targetDogu("different-dogu", "official/database"), "read V2 Dogu for its short name"},
		{targetDogu("database", "official/legacy/database"), "invalid V2 Dogu name"},
		{targetDogu("database", "database.with.dots"), "invalid V2 Dogu short name"},
	}
	for _, test := range tests {
		provider := testMountJobProvider(newTargetReader(t, test.dogu), "/data")
		_, err := provider.claimMount(context.Background(), key, discovery.DoguV2)
		require.ErrorContains(t, err, test.wantError)
	}
	key.PVCName = "../data"
	provider := testMountJobProvider(nil, "/data")
	_, err := provider.claimMount(context.Background(), key, discovery.DoguV3)
	require.ErrorContains(t, err, `invalid PVC name "../data"`)
}

func TestValidateClaimMountRejectsDuplicateNamesAndPaths(t *testing.T) {
	mount := corev1.VolumeMount{Name: "data-0", MountPath: "/data/dogu/database/data-0"}
	require.ErrorContains(t, validateClaimMount(mount, nil, map[string]string{mount.Name: "first-pvc"}, nil), `volume name "data-0" is already used by PVC "first-pvc"`)
	require.ErrorContains(t, validateClaimMount(mount, nil, nil, map[string]string{mount.MountPath: "first-pvc"}), `mount path "/data/dogu/database/data-0" is already used by PVC "first-pvc"`)
	mount.Name = "invalid.name"
	require.ErrorContains(t, validateClaimMount(mount, nil, nil, nil), `invalid volume name "invalid.name"`)
}

func TestImportJobRejectsMountOverlappingTLSMount(t *testing.T) {
	resources := newTargetReader(t, targetV3Dogu("database", "data-0"), targetPVC("data-0", nil))
	provider := testMountJobProvider(resources, "/etc/custom-certs/exporter")
	job, err := provider.createImportJob(context.Background())
	require.ErrorContains(t, err, `PVC "data-0" for dogu "database"`)
	require.ErrorContains(t, err, "tls-ca-volume")
	require.Nil(t, job)
}

func testMountJobProvider(resources client.Reader, basePath string) jobProvider {
	return jobProvider{
		targetResources:    resources,
		targetNamespace:    testTargetNamespace,
		doguVolumeBasePath: basePath,
		sshConfig:          configuration.SSH{PrivateSSHKeyPath: "/.ssh/privateKey"},
		apiConfig:          configuration.API{TLSCertificateConfigMapName: "test-ca"},
	}
}

func newTargetReader(t *testing.T, objects ...client.Object) client.Reader {
	t.Helper()
	scheme := runtime.NewScheme()
	builder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme)
	require.NoError(t, builder.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func targetMetadata(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: testTargetNamespace}
}

func targetDogu(name, qualifiedName string) *doguv3.Dogu {
	return &doguv3.Dogu{ObjectMeta: targetMetadata(name), Spec: doguv3.DoguSpec{Name: qualifiedName}}
}

func targetV3Dogu(name string, claims ...string) *doguv3.Dogu {
	dogu := targetDogu(name, "official/"+name)
	dogu.Spec.DoguApiVersion = doguv3.DoguApiVersionV3
	for _, claim := range claims {
		dogu.Status.VolumeStatus = append(dogu.Status.VolumeStatus, doguv3.VolumeStatus{ClaimName: claim})
	}
	return dogu
}

func targetPVC(name string, labels map[string]string) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: targetMetadata(name)}
	pvc.Labels = labels
	return pvc
}

func targetVolume(claimName string) corev1.Volume {
	return corev1.Volume{
		Name: claimName,
		VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName},
		},
	}
}
