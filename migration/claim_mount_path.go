package migration

import (
	"fmt"
	"path"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	"k8s.io/apimachinery/pkg/util/validation"
)

// RelativeClaimMountPath returns the path below doguVolumeBasePath for a V3
// dogu or component PVC. V2 dogus use the existing short-name path.
func RelativeClaimMountPath(key discovery.ClaimKey) (string, error) {
	switch key.OwnerType {
	case discovery.OwnerDogu, discovery.OwnerComponent:
	default:
		return "", fmt.Errorf("PVC %q for owner %q has unsupported owner type %q", key.PVCName, key.OwnerName, key.OwnerType)
	}
	if problems := validation.IsDNS1123Subdomain(key.OwnerName); len(problems) > 0 {
		return "", fmt.Errorf("PVC %q for %s has invalid owner name %q: %s", key.PVCName, key.OwnerType, key.OwnerName, strings.Join(problems, ", "))
	}
	if problems := validation.IsDNS1123Subdomain(key.PVCName); len(problems) > 0 {
		return "", fmt.Errorf("invalid PVC name %q for %s %q: %s", key.PVCName, key.OwnerType, key.OwnerName, strings.Join(problems, ", "))
	}
	return path.Join(string(key.OwnerType), key.OwnerName, key.PVCName), nil
}
