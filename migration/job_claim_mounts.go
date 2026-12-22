package migration

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strings"

	dogucommons "github.com/cloudogu/ces-commons-lib/dogu"
	"github.com/cloudogu/ces-exporter/discovery"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type claimOwner struct {
	ownerType discovery.OwnerType
	name      string
}

// DiscoverTargetPVCMounts builds the writable mounts for the claims selected in
// the target namespace. Reserved mounts are used to detect path and name conflicts.
func DiscoverTargetPVCMounts(ctx context.Context, resources client.Reader, namespace, basePath string, reserved []corev1.VolumeMount) ([]corev1.Volume, []corev1.VolumeMount, error) {
	provider := jobProvider{targetResources: resources, targetNamespace: namespace, doguVolumeBasePath: basePath}
	mounts, _, err := provider.discoverClaimMounts(ctx, reserved)
	return mounts.volumes, mounts.mounts, err
}

func (j jobProvider) discoverClaimMounts(ctx context.Context, reserved []corev1.VolumeMount) (volumeMounts, discovery.Inventory, error) {
	inventory, err := discovery.New(j.targetResources).Inventory(ctx, j.targetNamespace, discovery.WithoutDogus(j.excludedDogus...))
	if err != nil {
		return volumeMounts{}, discovery.Inventory{}, fmt.Errorf("discover target PVCs in namespace %q: %w", j.targetNamespace, err)
	}
	if plan, ok := ctx.Value(planKey{}).(*Plan); ok {
		selected := map[claimOwner]bool{}
		for _, owner := range plan.Owners {
			selected[claimOwner{owner.Type, owner.Name}] = true
		}
		inventory.Claims = slices.DeleteFunc(inventory.Claims, func(claim discovery.Claim) bool {
			return !selected[claimOwner{claim.OwnerType, claim.OwnerName}]
		})
	}
	result, err := j.createClaimMounts(ctx, inventory, reserved)
	if err != nil {
		return volumeMounts{}, discovery.Inventory{}, fmt.Errorf("mount target PVCs in namespace %q: %w", j.targetNamespace, err)
	}
	return result, inventory, nil
}

func (j jobProvider) createClaimMounts(ctx context.Context, inventory discovery.Inventory, reserved []corev1.VolumeMount) (volumeMounts, error) {
	if len(inventory.Claims) == 0 {
		return volumeMounts{}, nil
	}
	if !path.IsAbs(j.doguVolumeBasePath) || strings.ContainsAny(j.doguVolumeBasePath, ":\x00") {
		return volumeMounts{}, fmt.Errorf("invalid doguVolumeBasePath %q", j.doguVolumeBasePath)
	}
	owners := make(map[claimOwner]discovery.Category, len(inventory.Owners))
	for _, owner := range inventory.Owners {
		key := claimOwner{owner.Type, owner.Name}
		if _, found := owners[key]; found {
			return volumeMounts{}, fmt.Errorf("duplicate owner %s %q", owner.Type, owner.Name)
		}
		owners[key] = owner.Category
	}

	claims := slices.Clone(inventory.Claims)
	slices.SortFunc(claims, compareClaimsByPVCName)
	volumeNames := make(map[string]string, len(claims))
	mountPaths := make(map[string]string, len(claims))
	var result volumeMounts
	for index, claim := range claims {
		key := claim.ClaimKey
		if index > 0 && claims[index-1].PVCName == key.PVCName {
			previous := claims[index-1]
			return volumeMounts{}, fmt.Errorf("duplicate PVC %q for %s %q and %s %q", key.PVCName, previous.OwnerType, previous.OwnerName, key.OwnerType, key.OwnerName)
		}
		category := owners[claimOwner{key.OwnerType, key.OwnerName}]
		mount, err := j.claimMount(ctx, key, category)
		if err != nil {
			return volumeMounts{}, fmt.Errorf("PVC %q for %s %q: %w", key.PVCName, key.OwnerType, key.OwnerName, err)
		}
		if err := validateClaimMount(mount, reserved, volumeNames, mountPaths); err != nil {
			return volumeMounts{}, fmt.Errorf("PVC %q for %s %q: %w", key.PVCName, key.OwnerType, key.OwnerName, err)
		}
		volumeNames[mount.Name] = key.PVCName
		mountPaths[mount.MountPath] = key.PVCName
		result.volumes = append(result.volumes, corev1.Volume{
			Name: mount.Name,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: key.PVCName},
			},
		})
		result.mounts = append(result.mounts, mount)
	}
	return result, nil
}

func compareClaimsByPVCName(a, b discovery.Claim) int {
	return cmp.Compare(a.PVCName, b.PVCName)
}

func (j jobProvider) claimMount(ctx context.Context, key discovery.ClaimKey, category discovery.Category) (corev1.VolumeMount, error) {
	relativePath, err := RelativeClaimMountPath(key)
	if err != nil {
		return corev1.VolumeMount{}, err
	}

	var volumeName string
	switch {
	case category == discovery.DoguV2 && key.OwnerType == discovery.OwnerDogu:
		doguName, err := j.v2DoguName(ctx, key.OwnerName)
		if err != nil {
			return corev1.VolumeMount{}, err
		}
		relativePath = doguName
		volumeName = doguName + "-data"
	case category == discovery.DoguV3 && key.OwnerType == discovery.OwnerDogu,
		category == discovery.Component && key.OwnerType == discovery.OwnerComponent:
		// The relative path contains the complete claim key. SHA-224 in hex
		// leaves the volume name within the 63-character DNS label limit.
		volumeName = fmt.Sprintf("pvc-%x", sha256.Sum224([]byte(relativePath)))
	default:
		return corev1.VolumeMount{}, fmt.Errorf("missing or incompatible owner category %q", category)
	}
	return corev1.VolumeMount{Name: volumeName, MountPath: path.Join(j.doguVolumeBasePath, relativePath)}, nil
}

func (j jobProvider) v2DoguName(ctx context.Context, ownerName string) (string, error) {
	var dogu doguv3.Dogu
	key := client.ObjectKey{Namespace: j.targetNamespace, Name: ownerName}
	if err := j.targetResources.Get(ctx, key, &dogu); err != nil {
		return "", fmt.Errorf("read V2 Dogu for its short name: %w", err)
	}
	shortName := dogu.Spec.Name
	if strings.Contains(shortName, "/") {
		qualifiedName, err := dogucommons.QualifiedNameFromString(shortName)
		if err != nil {
			return "", fmt.Errorf("invalid V2 Dogu name %q: %w", shortName, err)
		}
		shortName = qualifiedName.SimpleName.String()
	}
	if problems := validation.IsDNS1123Label(shortName); len(problems) != 0 {
		return "", fmt.Errorf("invalid V2 Dogu short name %q: %s", shortName, strings.Join(problems, ", "))
	}
	return shortName, nil
}

func validateClaimMount(mount corev1.VolumeMount, reserved []corev1.VolumeMount, volumeNames, mountPaths map[string]string) error {
	if problems := validation.IsDNS1123Label(mount.Name); len(problems) != 0 {
		return fmt.Errorf("invalid volume name %q: %s", mount.Name, strings.Join(problems, ", "))
	}
	if other, found := volumeNames[mount.Name]; found {
		return fmt.Errorf("volume name %q is already used by PVC %q", mount.Name, other)
	}
	if other, found := mountPaths[mount.MountPath]; found {
		return fmt.Errorf("mount path %q is already used by PVC %q", mount.MountPath, other)
	}
	for _, existing := range reserved {
		if mount.Name == existing.Name || mountPathsOverlap(mount.MountPath, path.Clean(existing.MountPath)) {
			return fmt.Errorf("mount %q at %q conflicts with job mount %q at %q", mount.Name, mount.MountPath, existing.Name, existing.MountPath)
		}
	}
	return nil
}

func mountPathsOverlap(first, second string) bool {
	return first == second ||
		strings.HasPrefix(first, strings.TrimSuffix(second, "/")+"/") ||
		strings.HasPrefix(second, strings.TrimSuffix(first, "/")+"/")
}
