package migration

import (
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/require"
)

func TestRelativeClaimMountPath(t *testing.T) {
	t.Run("distinguishes claims and owner types", func(t *testing.T) {
		for key, expected := range map[discovery.ClaimKey]string{
			{OwnerType: discovery.OwnerDogu, OwnerName: "database", PVCName: "data-0"}:      "dogu/database/data-0",
			{OwnerType: discovery.OwnerDogu, OwnerName: "database", PVCName: "data-1"}:      "dogu/database/data-1",
			{OwnerType: discovery.OwnerComponent, OwnerName: "database", PVCName: "data-0"}: "component/database/data-0",
		} {
			actual, err := RelativeClaimMountPath(key)
			require.NoError(t, err)
			require.Equal(t, expected, actual)
		}
	})

	t.Run("rejects invalid keys with resource context", func(t *testing.T) {
		for _, key := range []discovery.ClaimKey{
			{OwnerType: "unknown", OwnerName: "database", PVCName: "data-0"},
			{OwnerType: discovery.OwnerDogu, OwnerName: "..", PVCName: "data-0"},
			{OwnerType: discovery.OwnerComponent, OwnerName: "database", PVCName: "nested/data-0"},
		} {
			actual, err := RelativeClaimMountPath(key)
			require.ErrorContains(t, err, key.OwnerName)
			require.ErrorContains(t, err, key.PVCName)
			require.Empty(t, actual)
		}
	})
}
