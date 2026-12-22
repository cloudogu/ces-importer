package migration

import (
	"context"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestBuildPlanRequiresBijection(t *testing.T) {
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: "nexus", Category: discovery.DoguV3}
	key := discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: "data"}
	claim := discovery.Claim{ClaimKey: key}
	entry := Export{ClaimKey: key, EndpointID: "statefulset.db.0", SourcePath: "/export/data"}
	other := entry
	other.PVCName = "other"
	for _, tc := range []struct {
		name      string
		claims    []discovery.Claim
		entries   []Export
		wantError string
	}{
		{"matched", []discovery.Claim{claim}, []Export{entry}, ""},
		{"missing", []discovery.Claim{claim}, nil, "missing source PVC data"},
		{"extra", []discovery.Claim{claim}, []Export{entry, other}, "PVC other"},
		{"ambiguous source", []discovery.Claim{claim}, []Export{entry, entry}, "duplicate source PVC data"},
		{"ambiguous target", []discovery.Claim{claim, claim}, []Export{entry}, "ambiguous target PVC data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := BuildPlan(t.Context(), discovery.Inventory{Owners: []discovery.Owner{owner}, Claims: tc.claims}, nil, nil, func(context.Context, discovery.Owner) ([]Export, error) { return tc.entries, nil })
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Nil(t, plan)
				return
			}
			require.NoError(t, err)
			require.Equal(t, entry, plan.Transfers[0].Export)
		})
	}
}

func TestResourcePVCs(t *testing.T) {
	owner := discovery.Owner{Type: discovery.OwnerComponent, Name: "idp", Category: discovery.Component}
	key := discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: "db"}
	target := discovery.Inventory{Owners: []discovery.Owner{owner}, Claims: []discovery.Claim{{ClaimKey: key}}}
	source := []discovery.Resource{{Owner: owner}}
	require.NoError(t, validateResourcePVCs(source, target))
	source[0].PVCs = []discovery.ResourcePVC{}
	require.ErrorContains(t, validateResourcePVCs(source, target), "missing source PVC db")
	source[0].PVCs = []discovery.ResourcePVC{{PVCName: "db", CapacityBytes: 123}}
	require.NoError(t, validateResourcePVCs(source, target))
	require.ErrorContains(t, validateResourcePVCs(source, discovery.Inventory{}), "component idp")
}
