package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/migration"
	"github.com/cloudogu/ces-importer/migration/sync"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type legacyConfigRecorder struct{ called bool }

func (c *legacyConfigRecorder) SyncConfig(context.Context) error { c.called = true; return nil }

func TestMixedImportJob(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("transfer failure %t", fail), func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			script := "#!/bin/sh\nexit 0\n"
			if fail {
				script = "#!/bin/sh\nexit 23\n"
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "rsync"), []byte(script), 0700))
			plan := &migration.Plan{Owners: []discovery.Owner{
				{Type: "dogu", Name: "legacy", Category: discovery.DoguV2},
				{Type: "dogu", Name: "modern", Category: discovery.DoguV3},
				{Type: "component", Name: "idp", Category: discovery.Component},
			}}
			for i, owner := range []discovery.Owner{plan.Owners[0], plan.Owners[1], plan.Owners[1], plan.Owners[2]} {
				id := fmt.Sprintf("endpoint-%d", i)
				mount := filepath.Join(dir, id)
				require.NoError(t, os.MkdirAll(filepath.Join(mount, "data"), 0700))
				key := discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: id}
				plan.Transfers = append(plan.Transfers, migration.Transfer{Export: migration.Export{ClaimKey: key, EndpointID: id, SourcePath: "/source/" + id}, Mount: mount})
			}
			var calls []string
			mux := http.NewServeMux()
			mux.HandleFunc("POST /ces-exporter/v2/export/{type}/{name}/{id}", func(w http.ResponseWriter, r *http.Request) {
				id := r.PathValue("id")
				calls = append(calls, id)
				fmt.Fprintf(w, `{"ownerType":%q,"ownerName":%q,"endpointId":%q,"exporterPort":7022,"pvcs":[{"pvcName":%q,"sourcePath":%q}]}`, r.PathValue("type"), r.PathValue("name"), id, id, "/source/"+id)
			})
			mux.HandleFunc("GET /ces-exporter/v2/configuration/dogu/modern", func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, "modern")
				fmt.Fprint(w, `{"resources":[],"doguValues":{}}`)
			})
			mux.HandleFunc("GET /ces-exporter/v2/configuration/component/idp", func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, "idp")
				fmt.Fprint(w, `{"resources":[]}`)
			})
			server := httptest.NewTLSServer(mux)
			defer server.Close()
			api := exporter.NewService(exporter.NewClient(strings.TrimPrefix(server.URL, "https://"), "key", exporter.WithCustomHTTPClient(server.Client())))
			scheme := runtime.NewScheme()
			require.NoError(t, doguv3.AddToScheme(scheme))
			d := &doguv3.Dogu{ObjectMeta: metav1.ObjectMeta{Name: "modern", Namespace: "target"}, Spec: doguv3.DoguSpec{DoguApiVersion: doguv3.DoguApiVersionV3}}
			target := fake.NewClientBuilder().WithScheme(scheme).WithObjects(d).Build()
			config := &legacyConfigRecorder{}
			job := ImportExecuter{plan: plan, api: api, target: target, namespace: "target", configSyncer: config,
				dataSyncer: sync.NewRsyncSyncer("source", "user", "key", api, api, nil, dir, nil, nil, false)}
			err := job.Start(t.Context())
			server.Close()
			if fail {
				require.ErrorContains(t, err, "rsync exited")
				require.Equal(t, []string{"endpoint-0"}, calls)
				require.False(t, config.called)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"endpoint-0", "endpoint-1", "endpoint-2", "endpoint-3", "modern", "idp"}, calls)
			require.True(t, config.called)
		})
	}
}
