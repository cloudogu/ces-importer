package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/migration"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
)

func targetInventoryServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	jsonResponse := func(path, body string) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, body)
		})
	}
	jsonResponse("/api", `{"kind":"APIVersions","apiVersion":"v1","versions":[]}`)
	jsonResponse("/apis", `{"kind":"APIGroupList","apiVersion":"v1","groups":[
		{"name":"k8s.cloudogu.com","versions":[{"groupVersion":"k8s.cloudogu.com/v3beta1","version":"v3beta1"},{"groupVersion":"k8s.cloudogu.com/v1","version":"v1"}],
		 "preferredVersion":{"groupVersion":"k8s.cloudogu.com/v3beta1","version":"v3beta1"}},
		{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}}
	]}`)
	jsonResponse("/apis/k8s.cloudogu.com", `{"kind":"APIGroup","apiVersion":"v1","name":"k8s.cloudogu.com",
		"versions":[{"groupVersion":"k8s.cloudogu.com/v3beta1","version":"v3beta1"},{"groupVersion":"k8s.cloudogu.com/v1","version":"v1"}],
		"preferredVersion":{"groupVersion":"k8s.cloudogu.com/v3beta1","version":"v3beta1"}}`)
	jsonResponse("/apis/k8s.cloudogu.com/v3beta1", `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"k8s.cloudogu.com/v3beta1",
		"resources":[{"name":"dogus","namespaced":true,"kind":"Dogu","verbs":["list"]}]}`)
	jsonResponse("/apis/k8s.cloudogu.com/v1", `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"k8s.cloudogu.com/v1",
		"resources":[{"name":"components","namespaced":true,"kind":"Component","verbs":["list"]}]}`)
	jsonResponse("/apis/apps", `{"kind":"APIGroup","apiVersion":"v1","name":"apps",
		"versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}}`)
	jsonResponse("/apis/apps/v1", `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"apps/v1",
		"resources":[{"name":"deployments","namespaced":true,"kind":"Deployment","verbs":["list"]},
		             {"name":"statefulsets","namespaced":true,"kind":"StatefulSet","verbs":["list"]}]}`)
	jsonResponse("/apis/k8s.cloudogu.com/v3beta1/namespaces/target/dogus", `{"kind":"DoguList","apiVersion":"k8s.cloudogu.com/v3beta1",
		"items":[{"metadata":{"name":"modern-cr","namespace":"target"},"spec":{"name":"modern","doguApiVersion":"v3","version":"1.0.0"}}]}`)
	jsonResponse("/apis/k8s.cloudogu.com/v1/namespaces/target/components", `{"kind":"ComponentList","apiVersion":"k8s.cloudogu.com/v1","items":[]}`)
	jsonResponse("/apis/apps/v1/namespaces/target/deployments", `{"kind":"DeploymentList","apiVersion":"apps/v1",
		"items":[{"metadata":{"name":"modern-web","namespace":"target","labels":{"k8s.cloudogu.com/dogu.name":"modern"}},"spec":{"replicas":0}}]}`)
	jsonResponse("/apis/apps/v1/namespaces/target/statefulsets", `{"kind":"StatefulSetList","apiVersion":"apps/v1","items":[]}`)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestTargetInventoryReaderUsesConfiguredNamespace(t *testing.T) {
	server := targetInventoryServer(t)

	read, err := newTargetInventoryReader(&rest.Config{Host: server.URL}, "target")
	require.NoError(t, err)
	resources, err := read(t.Context())
	require.NoError(t, err)
	require.Equal(t, []discovery.Resource{{
		Owner:    discovery.Owner{Type: discovery.OwnerDogu, Name: "modern-cr", Category: discovery.DoguV3},
		DoguName: "modern",
		Version:  "1.0.0",
		Workloads: ptr.To([]discovery.ResourceWorkload{{
			ResourceRef:     discovery.ResourceRef{Kind: "Deployment", Name: "modern-web"},
			DesiredReplicas: ptr.To(int32(0)),
		}}),
	}}, resources)
}

func TestSystemInfoValidatorReportsInvalidTargetTLSConfiguration(t *testing.T) {
	validator, err := newSystemInfoValidator(&rest.Config{
		Host:            "https://127.0.0.1",
		TLSClientConfig: rest.TLSClientConfig{CAFile: filepath.Join(t.TempDir(), "missing-ca.pem")},
	}, configuration.General{Namespace: "target"}, nil)

	require.ErrorContains(t, err, "create target discovery client")
	require.ErrorContains(t, err, "missing-ca.pem")
	require.Nil(t, validator)
}

func TestSystemInfoValidatorUsesExporterAndTargetInventories(t *testing.T) {
	target := targetInventoryServer(t)
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/ces-exporter/v2/resources" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[{
			"ownerType":"dogu","ownerName":"modern-cr","category":"doguv3","doguName":"modern","version":"1.0.0",
			"workloads":[{"kind":"Deployment","name":"modern-web","desiredReplicas":2}]
		}]`)
	}))
	t.Cleanup(source.Close)
	service := exporter.NewSystemInfoService(exporter.NewClient(strings.TrimPrefix(source.URL, "https://"), "key",
		exporter.WithCustomHTTPClient(source.Client())))
	exporterInfo := &migration.SystemInfo{IsMultinode: true}
	importerInfo := &migration.SystemInfo{}

	cfg := configuration.General{Namespace: "target"}
	validator, err := newSystemInfoValidator(&rest.Config{Host: target.URL}, cfg, service)
	require.NoError(t, err)
	require.ErrorContains(t, validator.Validate(t.Context(), exporterInfo, importerInfo),
		`V3 dogu "modern-cr" workload Deployment "modern-web" desired replica count differs: source 2, target 0`)

	cfg.ExcludedDogus = []string{"official/modern"}
	validator, err = newSystemInfoValidator(&rest.Config{Host: target.URL}, cfg, service)
	require.NoError(t, err)
	require.NoError(t, validator.Validate(t.Context(), exporterInfo, importerInfo))
}
