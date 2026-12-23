package exporter

import (
	"context"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/migration"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateActive(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		err        error
	}{
		{"active", `{"state":"active"}`, nil},
		{"inactive", `{"state":"inactive","reason":"pending"}`, nil},
		{"invalid", `{}`, nil},
		{"timeout", "", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			api := newMockApiClient(t)
			api.EXPECT().DoGetRequest(mock.Anything, "/v2/export/mode").Return([]byte(tc.body), tc.err).Once()
			err := NewExportModeService(api).ValidateActive(ctx)
			if tc.name == "active" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if tc.name == "inactive" {
				require.ErrorContains(t, err, "pending")
			}
		})
	}
}

func TestInventoryAndModeExclusions(t *testing.T) {
	excluded := []string{"official/backup", "other"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query()["excludeDogu"]; len(got) != 2 || got[0] != excluded[0] || got[1] != excluded[1] {
			t.Errorf("unexpected exclusions on %s", r.URL)
		}
		if strings.HasSuffix(r.URL.Path, "/resources") {
			w.Write([]byte("[]"))
			return
		}
		w.Write([]byte(`{"state":"active","isActive":true}`))
	}))
	defer server.Close()
	service := NewServiceFromConfig(configuration.API{ExporterHost: strings.TrimPrefix(server.URL, "https://"), SkipTLSVerify: true}, excluded...)
	_, err := service.GetResources(t.Context())
	require.NoError(t, err)
	require.NoError(t, service.ValidateActive(t.Context()))
	_, err = service.GetExportMode(t.Context())
	require.NoError(t, err)
}

func TestOwnerExportsSelectAndConfiguration(t *testing.T) {
	ctx := t.Context()
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: "nexus", Category: discovery.DoguV3}
	entry := migration.Export{ClaimKey: discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: "data"}, EndpointID: "statefulset.db-0", SourcePath: "/var/lib/data"}

	t.Run("exports", func(t *testing.T) {
		api := newMockApiClient(t)
		api.EXPECT().DoGetRequest(ctx, "/v2/export/dogu/nexus").Return([]byte(`[{"ownerType":"dogu","ownerName":"nexus","pvcName":"data","endpointID":"statefulset.db-0","sourcePath":"/var/lib/data"}]`), nil)
		got, err := NewExportDoguService(api).Exports(ctx, owner)
		require.NoError(t, err)
		require.Equal(t, []migration.Export{entry}, got)
	})

	t.Run("exports rejects invalid response", func(t *testing.T) {
		for _, body := range []string{"{", "null", `[{"ownerType":"dogu","ownerName":"nexus","pvcName":"bad/name","endpointID":"db","sourcePath":"/data"}]`} {
			api := newMockApiClient(t)
			api.EXPECT().DoGetRequest(ctx, "/v2/export/dogu/nexus").Return([]byte(body), nil)
			_, err := NewExportDoguService(api).Exports(ctx, owner)
			require.Error(t, err)
		}
	})

	t.Run("select", func(t *testing.T) {
		api := newMockApiClient(t)
		api.EXPECT().DoPostRequest(ctx, "/v2/export/dogu/nexus/statefulset.db-0", nil).Return([]byte(`{"ownerType":"dogu","ownerName":"nexus","endpointID":"statefulset.db-0","exporterPort":7022,"pvcs":[{"pvcName":"data","sourcePath":"/var/lib/data"}]}`), nil)
		port, err := NewExportDoguService(api).Select(ctx, entry)
		require.NoError(t, err)
		require.Equal(t, 7022, port)
	})

	t.Run("select rejects mismatches", func(t *testing.T) {
		for _, body := range []string{"{", `{"ownerType":"dogu","ownerName":"nexus","endpointID":"wrong","exporterPort":7022,"pvcs":[]}`, `{"ownerType":"dogu","ownerName":"nexus","endpointID":"statefulset.db-0","exporterPort":7022,"pvcs":[{"pvcName":"data","sourcePath":"/changed"}]}`, `{"ownerType":"dogu","ownerName":"nexus","endpointID":"statefulset.db-0","exporterPort":0,"pvcs":[]}`, `{"ownerType":"dogu","ownerName":"nexus","endpointID":"statefulset.db-0","exporterPort":7022,"pvcs":[]}`} {
			api := newMockApiClient(t)
			api.EXPECT().DoPostRequest(ctx, "/v2/export/dogu/nexus/statefulset.db-0", nil).Return([]byte(body), nil)
			_, err := NewExportDoguService(api).Select(ctx, entry)
			require.Error(t, err)
		}
	})

	t.Run("owner config", func(t *testing.T) {
		api := newMockApiClient(t)
		api.EXPECT().DoGetRequest(ctx, "/v2/configuration/dogu/nexus").Return([]byte(`{"resources":[]}`), nil)
		_, err := NewConfigService(api).OwnerConfig(ctx, owner)
		require.NoError(t, err)
	})
}

func TestV2RequestFailures(t *testing.T) {
	ctx := t.Context()
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: "nexus"}
	api := newMockApiClient(t)
	service := NewService(api)
	api.EXPECT().DoGetRequest(mock.Anything, pathV2ExportMode).Return([]byte("{"), nil)
	require.Error(t, service.ValidateActive(ctx))
	api.EXPECT().DoGetRequest(ctx, "/v2/export/dogu/nexus").Return(nil, context.DeadlineExceeded)
	_, err := service.Exports(ctx, owner)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	entry := migration.Export{ClaimKey: discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name}, EndpointID: "db"}
	api.EXPECT().DoPostRequest(ctx, "/v2/export/dogu/nexus/db", nil).Return(nil, context.DeadlineExceeded)
	_, err = service.Select(ctx, entry)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	api.EXPECT().DoGetRequest(ctx, "/v2/configuration/dogu/nexus").Return(nil, context.DeadlineExceeded).Once()
	api.EXPECT().DoGetRequest(ctx, "/v2/configuration/dogu/nexus").Return([]byte("{"), nil).Once()
	_, err = service.OwnerConfig(ctx, owner)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = service.OwnerConfig(ctx, owner)
	require.ErrorContains(t, err, "invalid owner configuration response")
}
