package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/stretchr/testify/require"
)

func TestPreflightCandidates(t *testing.T) {
	for _, available := range []string{"cas", "lop-idp", "neither"} {
		t.Run(available, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /ces-exporter/v2/export/{type}/{name}", func(w http.ResponseWriter, r *http.Request) {
				if r.PathValue("type") == "component" && r.PathValue("name") != "lop-idp" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `[{"ownerType":%q,"ownerName":%q,"pvcName":"data","endpointId":"deployment.web","sourcePath":"/export/data"}]`, r.PathValue("type"), r.PathValue("name"))
			})
			mux.HandleFunc("POST /ces-exporter/v2/export/{type}/{name}/deployment.web", func(w http.ResponseWriter, r *http.Request) {
				port := 7022
				if r.PathValue("name") == available {
					port = 7100
				}
				fmt.Fprintf(w, `{"ownerType":%q,"ownerName":%q,"endpointId":"deployment.web","exporterPort":%d,"pvcs":[{"pvcName":"data","sourcePath":"/export/data"}]}`, r.PathValue("type"), r.PathValue("name"), port)
			})
			server := httptest.NewTLSServer(mux)
			defer server.Close()
			service := exporter.NewExportDoguService(exporter.NewClient(strings.TrimPrefix(server.URL, "https://"), "key", exporter.WithCustomHTTPClient(server.Client())))
			err := checkCandidates(t.Context(), service, func(port int) error {
				if port != 7100 {
					return errors.New("unavailable")
				}
				return nil
			})
			if available == "neither" {
				require.ErrorContains(t, err, "unavailable")
				return
			}
			require.NoError(t, err)
		})
	}
}
