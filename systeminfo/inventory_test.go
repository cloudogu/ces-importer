package systeminfo

import (
	"context"
	"errors"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/migration"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
)

func TestMultinodeSystemEquality(t *testing.T) {
	legacy := discovery.Resource{
		Owner:    discovery.Owner{Type: discovery.OwnerDogu, Name: "legacy", Category: discovery.DoguV2},
		DoguName: "official/legacy",
		Version:  "1.0.0",
	}
	modern := inventoryDogu("modern", "1.0.0", inventoryWorkload("app", 2), inventoryWorkload("worker", 1))
	inverted := inventoryDogu("modern", "1.0.0", inventoryWorkload("app", 1), inventoryWorkload("worker", 2))
	empty := []discovery.Resource{}

	for _, tc := range []struct {
		name       string
		source     []discovery.Resource
		target     []discovery.Resource
		excluded   []string
		wantErrors []string
	}{
		{name: "matching mixed inventory", source: []discovery.Resource{legacy, modern}, target: []discovery.Resource{legacy, modern}},
		{name: "V2 version checked using inventory", source: []discovery.Resource{legacy}, target: []discovery.Resource{
			{Owner: legacy.Owner, DoguName: "premium/legacy", Version: "2.0.0"},
		}, wantErrors: []string{"version discrepancy for dogu official/legacy", "1.0.0", "2.0.0"}},
		{name: "exclusions apply to both generations and both sides", source: []discovery.Resource{legacy, modern},
			target:   []discovery.Resource{inventoryDogu("modern", "2.0.0", inventoryWorkload("extra", 3))},
			excluded: []string{"legacy", "official/modern"}},
		{name: "target-only excluded dogus", source: empty, target: []discovery.Resource{legacy, modern},
			excluded: []string{"official/legacy", "modern"}},
		{name: "source-only V3 dogu", source: []discovery.Resource{modern}, target: empty,
			wantErrors: []string{`V3 dogu "modern" is present in source and missing from target`}},
		{name: "target-only V3 dogu", source: empty, target: []discovery.Resource{modern},
			wantErrors: []string{`V3 dogu "modern" is present in target and missing from source`}},
		{name: "V3 version differs", source: []discovery.Resource{inventoryDogu("modern", "1.0.0")},
			target: []discovery.Resource{inventoryDogu("modern", "2.0.0")}, wantErrors: []string{`source "1.0.0", target "2.0.0"`}},
		{name: "equal replica sum with different counts", source: []discovery.Resource{modern}, target: []discovery.Resource{inverted},
			wantErrors: []string{`V3 dogu "modern" workload Deployment "app"`, "source 2, target 1", "source 1, target 2"}},
		{name: "different workload sets", source: []discovery.Resource{modern},
			target:     []discovery.Resource{inventoryDogu("modern", "1.0.0", inventoryWorkload("other", 2))},
			wantErrors: []string{`"worker" is present in source and missing from target`, `"other" is present in target and missing from source`}},
		{name: "both workload lists empty", source: []discovery.Resource{inventoryDogu("modern", "1.0.0")},
			target: []discovery.Resource{inventoryDogu("modern", "1.0.0")}},
		{name: "missing workload list", source: []discovery.Resource{modern},
			target:     []discovery.Resource{{Owner: modern.Owner, Version: modern.Version}},
			wantErrors: []string{`target V3 dogu "modern" has no workload list`}},
		{name: "invalid workload replica count", source: []discovery.Resource{inventoryDogu("modern", "1.0.0", discovery.ResourceWorkload{
			ResourceRef: discovery.ResourceRef{Kind: "Deployment", Name: "app"},
		})}, target: []discovery.Resource{modern}, wantErrors: []string{`source V3 dogu "modern" workload Deployment "app"`, "invalid desired replica count"}},
		{name: "duplicate workload identity", source: []discovery.Resource{modern},
			target:     []discovery.Resource{inventoryDogu("modern", "1.0.0", inventoryWorkload("app", 1), inventoryWorkload("app", 1))},
			wantErrors: []string{`target V3 dogu "modern" has duplicate workload Deployment "app"`}},
		{name: "missing inventory", target: empty, wantErrors: []string{"source resource inventory must be an array"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			validator := NewMultinodeValidator(tc.excluded, fixedInventory(tc.source, nil), fixedInventory(tc.target, nil))
			source := &migration.SystemInfo{IsMultinode: true, Components: []migration.Component{{Name: "core", Version: "1.0.0"}}}
			target := &migration.SystemInfo{
				Dogus:      []migration.Dogu{{Name: "legacy", Version: "old"}},
				Components: []migration.Component{{Name: "core", Version: "1.0.0"}, {Name: "ces-importer", Version: "1.0.0"}},
			}
			err := validator.Validate(t.Context(), source, target)
			if len(tc.wantErrors) == 0 {
				require.NoError(t, err)
			}
			for _, message := range tc.wantErrors {
				require.ErrorContains(t, err, message)
			}
		})
	}
}

func TestInventorySourceSelection(t *testing.T) {
	validator := &Validator{inventory: &inventoryValidator{
		source: fixedInventory(nil, errors.New("HTTP 404")),
		target: func(context.Context) ([]discovery.Resource, error) {
			t.Fatal("target inventory should not be requested")
			return nil, nil
		},
	}}
	require.NoError(t, validator.Validate(t.Context(), &migration.SystemInfo{}, &migration.SystemInfo{}))
	require.ErrorContains(t, validator.Validate(t.Context(), &migration.SystemInfo{IsMultinode: true}, &migration.SystemInfo{}),
		"read source resource inventory: HTTP 404")

	validator.inventory.source = fixedInventory([]discovery.Resource{}, nil)
	validator.inventory.target = fixedInventory(nil, errors.New("list Deployments: forbidden"))
	require.ErrorContains(t, validator.Validate(t.Context(), &migration.SystemInfo{IsMultinode: true}, &migration.SystemInfo{}),
		"read target resource inventory: list Deployments: forbidden")

	require.ErrorContains(t, NewValidator(nil).Validate(t.Context(), &migration.SystemInfo{IsMultinode: true}, &migration.SystemInfo{}),
		"resource inventory is required for a Multinode source")
}

func TestMultinodeSystemEqualityRejectsInvalidInventoryRecords(t *testing.T) {
	modern := inventoryDogu("modern", "1.0.0")
	legacy := discovery.Resource{
		Owner:    discovery.Owner{Type: discovery.OwnerDogu, Name: "legacy", Category: discovery.DoguV2},
		DoguName: "official/legacy",
		Version:  "1.0.0",
	}
	component := discovery.Resource{
		Owner:   discovery.Owner{Type: discovery.OwnerComponent, Name: "modern", Category: discovery.Component},
		Version: "1.0.0",
	}
	for _, tc := range []struct {
		name           string
		source, target []discovery.Resource
		wantError      string
	}{
		{name: "unknown owner type", source: []discovery.Resource{
			{Owner: discovery.Owner{Type: "service", Name: "modern", Category: discovery.DoguV3}, Version: "1.0.0"},
		}, wantError: `source inventory has invalid resource identity "service" "modern"`},
		{name: "duplicate owner across categories", source: []discovery.Resource{modern, {
			Owner: discovery.Owner{Type: discovery.OwnerDogu, Name: modern.Name, Category: discovery.DoguV2}, Version: modern.Version, DoguName: "official/modern",
		}}, wantError: `source inventory contains duplicate dogu "modern"`},
		{name: "missing version", source: []discovery.Resource{inventoryDogu("modern", "")},
			wantError: `source dogu "modern" has no version`},
		{name: "component with Dogu category", source: []discovery.Resource{{
			Owner: discovery.Owner{Type: discovery.OwnerComponent, Name: "core", Category: discovery.DoguV2}, Version: "1.0.0",
		}}, wantError: `source component "core" has invalid inventory category "doguv2"`},
		{name: "legacy Dogu without a comparison name", source: []discovery.Resource{{Owner: legacy.Owner, Version: legacy.Version}},
			wantError: `source V2 dogu "legacy" has no doguName`},
		{name: "legacy Dogus with duplicate normalized names", source: []discovery.Resource{legacy, {
			Owner: discovery.Owner{Type: discovery.OwnerDogu, Name: "other", Category: discovery.DoguV2}, Version: legacy.Version, DoguName: "premium/legacy",
		}}, wantError: `source V2 dogu "other" has an ambiguous normalized name "legacy"`},
		{name: "unsupported Dogu category", source: []discovery.Resource{{
			Owner: discovery.Owner{Type: discovery.OwnerDogu, Name: "modern", Category: "doguv4"}, Version: "1.0.0",
		}}, wantError: `source dogu "modern" has invalid inventory category "doguv4"`},
		{name: "missing workload name", source: []discovery.Resource{inventoryDogu("modern", "1.0.0", inventoryWorkload("", 1))},
			wantError: `source V3 dogu "modern" has invalid workload identity "Deployment" ""`},
		{name: "Dogu and component can have the same owner name", source: []discovery.Resource{modern, component}, target: []discovery.Resource{modern}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			validator := NewMultinodeValidator(nil, fixedInventory(tc.source, nil), fixedInventory(tc.target, nil))
			err := validator.Validate(t.Context(), &migration.SystemInfo{IsMultinode: true}, &migration.SystemInfo{})
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
		})
	}
}

func inventoryDogu(name, version string, workloads ...discovery.ResourceWorkload) discovery.Resource {
	if workloads == nil {
		workloads = []discovery.ResourceWorkload{}
	}
	return discovery.Resource{
		Owner:     discovery.Owner{Type: discovery.OwnerDogu, Name: name, Category: discovery.DoguV3},
		Version:   version,
		Workloads: &workloads,
	}
}

func inventoryWorkload(name string, replicas int32) discovery.ResourceWorkload {
	return discovery.ResourceWorkload{
		ResourceRef:     discovery.ResourceRef{Kind: "Deployment", Name: name},
		DesiredReplicas: ptr.To(replicas),
	}
}

func fixedInventory(resources []discovery.Resource, err error) func(context.Context) ([]discovery.Resource, error) {
	return func(context.Context) ([]discovery.Resource, error) { return resources, err }
}
