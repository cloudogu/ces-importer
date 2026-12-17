package main

import (
	"context"
	"testing"

	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/api/importer"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestCreateMigratorWiresTargetDiscovery(t *testing.T) {
	t.Setenv(configuration.EnvBaseConfigPathKey, "../../testdata/config")
	t.Setenv(configuration.EnvImporterNamespaceKey, "target")
	t.Setenv("API_KEY", "testAPIKEY")
	cfg, err := configuration.ReadCoordinatorConfig()
	require.NoError(t, err)

	namespace := cfg.General.Namespace
	kubernetes := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: cfg.API.SecretName, Namespace: namespace},
			Data:       map[string][]byte{cfg.API.SecretDataKey: []byte("testAPIKEY")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: cfg.SSH.SecretName, Namespace: namespace},
			Data:       map[string][]byte{cfg.SSH.SecretDataKey: []byte("test-private-key")},
		},
	)
	clients := importer.K8sClients{
		ConfigMap: kubernetes.CoreV1().ConfigMaps(namespace),
		Secret:    kubernetes.CoreV1().Secrets(namespace),
		Pod:       kubernetes.CoreV1().Pods(namespace),
		Pvc:       kubernetes.CoreV1().PersistentVolumeClaims(namespace),
		Job:       kubernetes.BatchV1().Jobs(namespace),
	}
	apiService := exporter.NewServiceFromConfig(cfg.API)
	reader, err := newDiscoveryClient(&rest.Config{Host: "https://kubernetes.test"})
	require.NoError(t, err)
	migrator, err := createMigrator(clients, reader, cfg, nil, apiService, nil)
	require.NoError(t, err)
	require.NotNil(t, migrator)

	_, err = createMigrator(clients, nil, cfg, nil, apiService, nil)
	require.ErrorContains(t, err, "job provider requires a Kubernetes reader and target namespace")

	jobs, err := clients.Job.List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Empty(t, jobs.Items)
}
