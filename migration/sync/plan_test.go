package sync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/migration"
	"github.com/stretchr/testify/require"
)

func TestSyncPlan(t *testing.T) {
	for _, scenario := range []string{"success", "selection fails", "rsync fails", "empty"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"lost+found", "_private"} {
				require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0700))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "ignored"), nil, 0600))
			if scenario != "empty" {
				require.NoError(t, os.Mkdir(filepath.Join(dir, "data"), 0700))
			}
			plan := migration.Plan{}
			for _, id := range []string{"first", "second"} {
				plan.Transfers = append(plan.Transfers, migration.Transfer{Export: migration.Export{ClaimKey: discovery.ClaimKey{OwnerName: "nexus", OwnerType: "dogu", PVCName: id}, SourcePath: "/remote/" + id, EndpointID: id}, Mount: dir})
			}
			var events []string
			rs := &RsyncSyncer{host: "source", makeCommand: func(name string, args ...string) command {
				require.Equal(t, "rsync", name)
				require.Equal(t, filepath.Join(dir, "data"), args[len(args)-1])
				events = append(events, args[len(args)-2])
				if scenario == "rsync fails" {
					return exec.Command("false")
				}
				return exec.Command("true")
			}}
			err := rs.SyncPlan(t.Context(), plan, func(ctx context.Context, e migration.Export) (int, error) {
				events = append(events, e.EndpointID)
				if scenario == "selection fails" {
					return 0, errors.New("unavailable")
				}
				return 7022, nil
			})
			switch scenario {
			case "success":
				require.NoError(t, err)
				require.Equal(t, []string{"first", "source:/remote/first/data/", "second", "source:/remote/second/data/"}, events)
			case "empty":
				require.NoError(t, err)
				require.Empty(t, events)
			case "selection fails":
				require.ErrorContains(t, err, "dogu nexus PVC first endpoint first")
				require.Equal(t, []string{"first"}, events)
			case "rsync fails":
				require.ErrorContains(t, err, "rsync exited")
				require.Len(t, events, 2)
			}
		})
	}
}
