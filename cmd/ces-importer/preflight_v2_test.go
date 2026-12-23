package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/cloudogu/ces-importer/configuration"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

type unavailableSSHSecret struct{}

func (unavailableSSHSecret) Get(context.Context, string, metav1.GetOptions) (*corev1.Secret, error) {
	return nil, errors.New("secret unavailable")
}

func TestPreflightSSHExporterCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		infoStatus, inventoryStatus int
		wantError                   string
	}{
		{"system info unavailable", 503, 200, "503"},
		{"inventory unavailable", 200, 503, "503"},
		{"legacy exporter", 200, 404, "secret unavailable"},
		{"v2 exporter", 200, 200, "cas: could not get secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /ces-exporter/system-info", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.infoStatus)
				fmt.Fprint(w, `{"isMultinode":true}`)
			})
			mux.HandleFunc("GET /ces-exporter/v2/resources", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.inventoryStatus)
				fmt.Fprint(w, `[]`)
			})
			mux.HandleFunc("GET /ces-exporter/v2/export/dogu/cas", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[{"ownerType":"dogu","ownerName":"cas","pvcName":"data","endpointID":"db","sourcePath":"/data"}]`)
			})
			mux.HandleFunc("POST /ces-exporter/v2/export/dogu/cas/db", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"ownerType":"dogu","ownerName":"cas","endpointID":"db","exporterPort":7022,"pvcs":[{"pvcName":"data","sourcePath":"/data"}]}`)
			})
			mux.HandleFunc("GET /ces-exporter/v2/export/component/lop-idp", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[]`)
			})
			server := httptest.NewTLSServer(mux)
			defer server.Close()
			api := exporter.NewService(exporter.NewClient(strings.TrimPrefix(server.URL, "https://"), "key", exporter.WithCustomHTTPClient(server.Client())))
			err := preflightSSH(api)(t.Context(), configuration.Coordinator{}, unavailableSSHSecret{}, api.ExportDoguService)
			require.ErrorContains(t, err, tc.wantError)
		})
	}
}
