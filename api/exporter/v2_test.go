package exporter

import (
	"context"
	"github.com/cloudogu/ces-importer/configuration"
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
