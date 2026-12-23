package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/migration"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestPrepareMigrationPlan(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ces-exporter/v2/export/mode":
			if r.URL.Query().Get("excludeDogu") == "inactive" {
				fmt.Fprint(w, `{"state":"inactive","reason":"pending"}`)
				return
			}
			fmt.Fprint(w, `{"state":"active"}`)
		default:
			fmt.Fprint(w, `{"isActive":true}`)
		}
	}))
	defer server.Close()
	apiClient := exporter.NewClient(strings.TrimPrefix(server.URL, "https://"), "key", exporter.WithCustomHTTPClient(server.Client()))
	api := exporter.NewService(apiClient)
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, componentv1.AddToScheme(scheme))
	target := fake.NewClientBuilder().WithScheme(scheme).Build()
	cfg := configuration.General{Namespace: "target"}
	validate := migration.NewExportModeValidatorApiClient(api.ExportModeService)
	prepare := newPlanPreparer(target, cfg, nil, api, validate)
	for _, info := range []*migration.SystemInfo{{}, {IsMultinode: true, LegacyExporter: true}} {
		plan, err := prepare(t.Context(), info, &migration.SystemInfo{})
		require.NoError(t, err)
		require.Nil(t, plan)
	}
	source := &migration.SystemInfo{IsMultinode: true}
	plan, err := prepare(t.Context(), source, &migration.SystemInfo{})
	require.NoError(t, err)
	require.NotNil(t, plan.Target)
	require.Empty(t, plan.Transfers)

	inactiveCfg := configuration.General{Namespace: "target", ExcludedDogus: []string{"inactive"}}
	inactiveAPI := exporter.NewServiceFromConfig(configuration.API{
		ExporterHost:  strings.TrimPrefix(server.URL, "https://"),
		SkipTLSVerify: true,
	}, inactiveCfg.ExcludedDogus...)
	_, err = newPlanPreparer(target, inactiveCfg, nil, inactiveAPI, validate)(t.Context(), source, &migration.SystemInfo{})
	require.ErrorContains(t, err, "pending")

	missing := discovery.Resource{Owner: discovery.Owner{Type: discovery.OwnerDogu, Name: "missing"}, PVCs: []discovery.ResourcePVC{{PVCName: "data"}}}
	source.Resources = []discovery.Resource{missing}
	_, err = prepare(t.Context(), source, &migration.SystemInfo{})
	require.ErrorContains(t, err, "unexpected or duplicate source PVC data")

	unregistered := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	prepare = newPlanPreparer(unregistered, cfg, nil, api, validate)
	_, err = prepare(t.Context(), source, &migration.SystemInfo{})
	require.Error(t, err)
	_, err = prepare(t.Context(), &migration.SystemInfo{IsMultinode: true, LegacyExporter: true}, &migration.SystemInfo{})
	require.Error(t, err)
}
