package systeminfo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/migration"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var errMissingTargetCapacity = errors.New("missing confirmed target capacity")

// PVCPlanner shares the validated source inventory and the target discovery
// used by the job. The returned work belongs to one migration only.
func (d *DoguVolumeResizer) PVCPlanner(reader discovery.Discovery, namespace string) migration.PVCPlanner {
	return func(ctx context.Context, source []discovery.Resource) (func(context.Context) error, error) {
		if source == nil {
			return nil, errors.New("missing source resource inventory")
		}
		target, err := reader.Inventory(ctx, namespace, discovery.WithoutDogus(d.excludedDogus...))
		if err != nil {
			return nil, fmt.Errorf("discover target PVCs: %w", err)
		}
		plans, err := d.planVolumes(ctx, source, target)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context) error {
			failures := make([]error, len(plans))
			var wg sync.WaitGroup
			for i, plan := range plans {
				wg.Go(func() { failures[i] = d.applyVolume(ctx, plan) })
			}
			wg.Wait()
			return errors.Join(failures...)
		}, nil
	}
}

type volumePair struct {
	owner               discovery.Owner
	name                string
	required, available int64
}

func capacityText(bytes int64) string {
	if bytes <= 0 {
		return "unknown"
	}
	return resource.NewQuantity(bytes, resource.BinarySI).String()
}

func (p *volumePair) failure(reason error) error {
	return fmt.Errorf("%s %s/%s PVC %q (target %s, required %s): %w",
		p.owner.Category, p.owner.Type, p.owner.Name, p.name,
		capacityText(p.available), capacityText(p.required), reason)
}

func (d *DoguVolumeResizer) includeVolumes(
	ctx context.Context, owner discovery.Resource, excluded []string,
) (bool, error) {
	if owner.Type != discovery.OwnerDogu {
		return true, nil
	}

	shortName := getDoguNameWithoutNamespace(owner.DoguName)
	if slices.Contains(excluded, owner.Name) || slices.Contains(excluded, shortName) {
		return false, nil
	}

	if owner.Category != discovery.DoguV2 {
		return true, nil
	}

	if owner.DoguName == doguNginx {
		return false, nil
	}

	return d.hasVolumeWithBackup(ctx, migration.Dogu{Name: owner.DoguName, Version: owner.Version})
}

func (d *DoguVolumeResizer) sourceVolumes(ctx context.Context, source []discovery.Resource) ([]volumePair, []error) {
	excluded := getExcludedDoguNames(d.excludedDogus)

	var pairs []volumePair
	var failures []error

	for _, owner := range source {
		// Exporters always send the list, even if it is empty. Without it, the
		// capacities are unknown and must not pass as "no PVCs".
		if owner.PVCs == nil {
			failures = append(failures, fmt.Errorf("%s %s/%s has no PVC list in the source inventory, the ces-exporter may be outdated",
				owner.Category, owner.Type, owner.Name))
			continue
		}
		if len(owner.PVCs) == 0 {
			continue
		}

		include, err := d.includeVolumes(ctx, owner, excluded)
		if err != nil {
			failures = append(failures, fmt.Errorf("doguv2 dogu/%s PVC %q: %w", owner.Name, owner.PVCs[0].PVCName, err))
			continue
		}

		if !include {
			continue
		}

		for _, claim := range owner.PVCs {
			pairs = append(pairs, volumePair{owner: owner.Owner, name: claim.PVCName, required: claim.CapacityBytes})
		}
	}

	return pairs, failures
}

// match checks both the transfer key and the uniqueness of the physical claim in its namespace.
func (p *volumePair) match(matches []discovery.Claim, sourceCount int) error {
	key := discovery.ClaimKey{OwnerType: p.owner.Type, OwnerName: p.owner.Name, PVCName: p.name}
	found := len(matches) == 1 && matches[0].ClaimKey == key
	if found {
		p.available = matches[0].CapacityBytes
	}
	var issues []error
	switch {
	case strings.TrimSpace(p.name) == "":
		issues = append(issues, errors.New("missing source PVC name"))
	case sourceCount > 1 || len(matches) > 1:
		issues = append(issues, errors.New("ambiguous PVC mapping"))
	case !found:
		issues = append(issues, errors.New("missing target PVC for owner"))
	case p.available <= 0:
		issues = append(issues, errMissingTargetCapacity)
	}
	if p.required <= 0 {
		issues = append(issues, errors.New("missing confirmed source capacity"))
	}
	return errors.Join(issues...)
}

func (d *DoguVolumeResizer) planVolumes(
	ctx context.Context, source []discovery.Resource, target discovery.Inventory,
) ([]volumePair, error) {
	pairs, failures := d.sourceVolumes(ctx, source)
	byName := make(map[string][]discovery.Claim)
	for _, claim := range target.Claims {
		byName[claim.PVCName] = append(byName[claim.PVCName], claim)
	}
	counts := map[string]int{}
	for _, pair := range pairs {
		counts[pair.name]++
	}
	var plans []volumePair
	for _, pair := range pairs {
		err := pair.match(byName[pair.name], counts[pair.name])
		if err != nil {
			failures = append(failures, pair.failure(err))
			continue
		}
		if pair.owner.Category != discovery.DoguV2 {
			if pair.available < pair.required {
				failures = append(failures, pair.failure(errors.New("target PVC too small")))
			}
			continue
		}
		state, err := d.volumeState(ctx, pair)
		if err != nil {
			failures = append(failures, pair.failure(err))
			continue
		}
		if state.available < state.expected {
			plans = append(plans, pair)
		}
	}
	if len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return plans, nil
}

type volumeState struct {
	dogu                                  *doguv2.Dogu
	available, minimum, request, expected int64
}

func (d *DoguVolumeResizer) volumeState(ctx context.Context, pair volumePair) (volumeState, error) {
	dogu, err := d.doguClient.Get(ctx, pair.owner.Name, metav1.GetOptions{})
	if err != nil {
		return volumeState{}, fmt.Errorf("read target dogu: %w", err)
	}
	minimum, err := dogu.GetMinDataVolumeSize()
	if err != nil {
		return volumeState{}, fmt.Errorf("read configured minimum: %w", err)
	}
	pvc, err := d.pvcClient.Get(ctx, pair.name, metav1.GetOptions{})
	if err != nil {
		return volumeState{}, fmt.Errorf("read target PVC: %w", err)
	}
	available := pvc.Status.Capacity.Storage().Value()
	if available <= 0 {
		return volumeState{}, errMissingTargetCapacity
	}
	request := pvc.Spec.Resources.Requests.Storage().Value()
	expected := max(pair.required, request)
	// The minimum alone is no reason to wait: Dogus without a configured size
	// report a default that their PVC may never reach. Once the PVC must grow
	// anyway, the Dogu's minimum is the size it grows to.
	if available < pair.required {
		expected = max(expected, minimum.Value())
	}
	return volumeState{
		dogu:      dogu,
		available: available,
		minimum:   minimum.Value(),
		request:   request,
		expected:  expected,
	}, nil
}

func (d *DoguVolumeResizer) applyVolume(ctx context.Context, pair volumePair) error {
	// Re-read both objects before writing. A concurrent Dogu update also
	// invalidates the resourceVersion used by Update.
	state, err := d.volumeState(ctx, pair)
	if err != nil {
		return pair.failure(err)
	}
	if state.available >= state.expected {
		return nil
	}
	pair.available = state.available
	expected := resource.NewQuantity(state.expected, resource.BinarySI)
	if max(state.minimum, state.request) < pair.required {
		dogu := state.dogu.DeepCopy()
		dogu.Spec.Resources.MinDataVolumeSize = *expected
		_, err = d.doguClient.Update(ctx, dogu, metav1.UpdateOptions{})
		if err != nil {
			return pair.failure(fmt.Errorf("request expansion to %s: %w", expected, err))
		}
	}
	err = d.waitForPVCResize(ctx, pair.name, expected)
	if err != nil {
		if ctx.Err() != nil {
			return pair.failure(err)
		}
		return pair.failure(fmt.Errorf("timeout waiting for %s (PVC request %s): %w",
			expected, capacityText(state.request), err))
	}
	return nil
}
