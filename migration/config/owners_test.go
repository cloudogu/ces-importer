package configuration

import (
	"encoding/json"
	"github.com/cloudogu/ces-exporter/discovery"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"testing"
)

func TestApplyOwner(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	metadata := metav1.ObjectMeta{Name: "demo", Namespace: "target", Labels: map[string]string{"preserve": "yes"}}
	d := &doguv3.Dogu{ObjectMeta: metadata, Spec: doguv3.DoguSpec{DoguApiVersion: doguv3.DoguApiVersionV3, Stopped: true, MappedValues: map[string]string{"old": "remove"}}}
	d.Spec.Values.Raw = []byte(`{"extra":true}`)
	secret := &corev1.Secret{ObjectMeta: metadata, Data: map[string][]byte{"obsolete": {1}}}
	target := fake.NewClientBuilder().WithScheme(scheme).WithObjects(d, secret).Build()
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: "demo", Category: discovery.DoguV3}
	var cfg OwnerConfiguration
	require.NoError(t, json.Unmarshal([]byte(`{"resources":[{"kind":"Secret","name":"demo","data":{"key":"YQ=="},"type":"Opaque"},{"kind":"ConfigMap","name":"demo","data":{"x":"b"},"binaryData":{"key":"YQ=="}}],"doguValues":{"values":{"nested":2},"mappedValues":{"new":"ok"}}}`), &cfg))
	ctx := t.Context()
	require.NoError(t, ApplyOwner(ctx, target, "target", owner, cfg))
	key := client.ObjectKeyFromObject(d)
	var got doguv3.Dogu
	require.NoError(t, target.Get(ctx, key, &got))
	require.JSONEq(t, `{"nested":2}`, string(got.Spec.Values.Raw))
	require.Equal(t, map[string]string{"new": "ok"}, got.Spec.MappedValues)
	require.True(t, got.Spec.Stopped)
	var s corev1.Secret
	require.NoError(t, target.Get(ctx, key, &s))
	require.Equal(t, metadata.Labels, s.Labels)
	require.Equal(t, map[string][]byte{"key": []byte("a")}, s.Data)
	var cm corev1.ConfigMap
	require.NoError(t, target.Get(ctx, key, &cm))
	require.Equal(t, "b", cm.Data["x"])
	require.Equal(t, s.Data, cm.BinaryData)
	cfg.DoguValues.Values = nil
	cfg.DoguValues.MappedValues = nil
	require.NoError(t, ApplyOwner(ctx, target, "target", owner, cfg))
	var cleared doguv3.Dogu
	require.NoError(t, target.Get(ctx, key, &cleared))
	require.Empty(t, cleared.Spec.MappedValues)
	require.Empty(t, cleared.Spec.Values.Raw)
}

func TestApplyOwnerRejectsInvalidConfiguration(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	legacy := &doguv3.Dogu{ObjectMeta: metav1.ObjectMeta{Name: "legacy", Namespace: "target"}}
	target := fake.NewClientBuilder().WithScheme(scheme).WithObjects(legacy).Build()
	component := discovery.Owner{Type: discovery.OwnerComponent, Name: "db", Category: discovery.Component}
	dogu := discovery.Owner{Type: discovery.OwnerDogu, Name: "legacy", Category: discovery.DoguV3}
	for _, tc := range []struct {
		name, body, failure string
		owner               discovery.Owner
	}{
		{"missing resources", "{}", "incomplete owner", component},
		{"empty resources", `{"resources":[]}`, "", component},
		{"unsupported kind", `{"resources":[{"kind":"Deployment","name":"db"}]}`, "Deployment db", component},
		{"invalid config map", `{"resources":[{"kind":"ConfigMap","name":"db","data":42}]}`, "ConfigMap db", component},
		{"untyped secret", `{"resources":[{"kind":"Secret","name":"db"}]}`, "Secret db", component},
		{"invalid secret", `{"resources":[{"kind":"Secret","name":"db","type":"Opaque","data":42}]}`, "Secret db", component},
		{"wrong Dogu version", `{"resources":[],"doguValues":{}}`, "patch Dogu legacy", dogu},
		{"missing Dogu", `{"resources":[],"doguValues":{}}`, "patch Dogu missing", discovery.Owner{Type: discovery.OwnerDogu, Name: "missing", Category: discovery.DoguV3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg OwnerConfiguration
			require.NoError(t, json.Unmarshal([]byte(tc.body), &cfg))
			err := ApplyOwner(t.Context(), target, "target", tc.owner, cfg)
			if tc.failure == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.failure)
		})
	}
}
