package migration

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	"k8s.io/apimachinery/pkg/util/validation"
)

var ErrLegacyExporter = errors.New("exporter has no v2 resource inventory")

const PlanEnv = "CES_IMPORT_PLAN"

type planKey struct{}

type Export struct {
	discovery.ClaimKey
	EndpointID string
	SourcePath string
}

type Transfer struct {
	Export
	Mount    string
	DoguName string
}

type Plan struct {
	Target    ComponentController `json:"-"`
	Owners    []discovery.Owner
	Transfers []Transfer
}

type OwnerExports func(context.Context, discovery.Owner) ([]Export, error)

// BuildPlan compares all claims before the coordinator changes the target.
func BuildPlan(ctx context.Context, inventory discovery.Inventory, resources, source []discovery.Resource, exports OwnerExports) (*Plan, error) {
	if err := validateResourcePVCs(source, inventory); err != nil {
		return nil, err
	}
	plan := &Plan{}
	names := map[string]string{}
	for _, resource := range resources {
		if resource.Type == discovery.OwnerDogu {
			names[resource.Name] = resource.DoguName
		}
	}
	seen := map[string]bool{}
	for _, owner := range inventory.Owners {
		name := ""
		if owner.Type == discovery.OwnerDogu {
			name = names[owner.Name]
		}
		plan.Owners = append(plan.Owners, owner)
		targets := map[discovery.ClaimKey]bool{}
		for _, claim := range inventory.ClaimsOf(owner) {
			if seen[claim.PVCName] {
				return nil, fmt.Errorf("%s %s: ambiguous target PVC %s", owner.Type, owner.Name, claim.PVCName)
			}
			seen[claim.PVCName] = true
			targets[claim.ClaimKey] = true
		}
		entries, err := exports(ctx, owner)
		if err != nil {
			return nil, fmt.Errorf("inventory for %s %s: %w", owner.Type, owner.Name, err)
		}
		for _, entry := range entries {
			if !targets[entry.ClaimKey] {
				return nil, fmt.Errorf("%s %s: unexpected or duplicate source PVC %s at endpoint %s", owner.Type, owner.Name, entry.PVCName, entry.EndpointID)
			}
			delete(targets, entry.ClaimKey)
			plan.Transfers = append(plan.Transfers, Transfer{Export: entry, DoguName: name})
		}
		for key := range targets {
			return nil, fmt.Errorf("%s %s: missing source PVC %s", owner.Type, owner.Name, key.PVCName)
		}
	}
	return plan, nil
}

// Older v2 exporters omit pvcs. For them the per-owner export endpoint
// remains the source of truth. An explicit empty list means no source claims.
func validateResourcePVCs(source []discovery.Resource, target discovery.Inventory) error {
	for _, resource := range source {
		if resource.PVCs == nil {
			continue
		}
		remaining := map[string]bool{}
		for _, claim := range target.ClaimsOf(resource.Owner) {
			remaining[claim.PVCName] = true
		}
		for _, pvc := range resource.PVCs {
			if !remaining[pvc.PVCName] {
				return fmt.Errorf("%s %s: unexpected or duplicate source PVC %s in resource inventory", resource.Type, resource.Name, pvc.PVCName)
			}
			delete(remaining, pvc.PVCName)
		}
		for name := range remaining {
			return fmt.Errorf("%s %s: missing source PVC %s in resource inventory", resource.Type, resource.Name, name)
		}
	}
	return nil
}

func (e Export) Validate(owner discovery.Owner) error {
	if e.OwnerType != owner.Type || e.OwnerName != owner.Name || len(validation.IsDNS1123Subdomain(e.PVCName)) > 0 ||
		e.EndpointID == "" || len(validation.IsValidLabelValue(e.EndpointID)) > 0 || !path.IsAbs(e.SourcePath) || path.Clean(e.SourcePath) != e.SourcePath || e.SourcePath == "/" || strings.ContainsAny(e.SourcePath, "\x00\r\n") {
		return fmt.Errorf("invalid export for %s %s PVC %s endpoint %s", owner.Type, owner.Name, e.PVCName, e.EndpointID)
	}
	return nil
}

func (p *Plan) bindMounts(inventory discovery.Inventory, mounts volumeMounts) error {
	paths := map[string]string{}
	for i, volume := range mounts.volumes {
		paths[volume.PersistentVolumeClaim.ClaimName] = mounts.mounts[i].MountPath
	}
	targets := map[discovery.ClaimKey]string{}
	for _, owner := range p.Owners {
		for _, claim := range inventory.ClaimsOf(owner) {
			targets[claim.ClaimKey] = paths[claim.PVCName]
		}
	}
	for i, t := range p.Transfers {
		mount := targets[t.ClaimKey]
		if mount == "" {
			return fmt.Errorf("%s %s PVC %s endpoint %s: missing target mount", t.OwnerType, t.OwnerName, t.PVCName, t.EndpointID)
		}
		p.Transfers[i].Mount = mount
		delete(targets, t.ClaimKey)
	}
	for key := range targets {
		return fmt.Errorf("%s %s: additional target PVC %s", key.OwnerType, key.OwnerName, key.PVCName)
	}
	return nil
}
