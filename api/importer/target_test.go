package importer

import (
	"github.com/cloudogu/ces-exporter/discovery"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"testing"
	"testing/synctest"
)

func TestTargetRestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheme := runtime.NewScheme()
		require.NoError(t, doguv3.AddToScheme(scheme))
		require.NoError(t, appsv1.AddToScheme(scheme))
		running := &doguv3.Dogu{ObjectMeta: metav1.ObjectMeta{Namespace: "target", Name: "running"}, Spec: doguv3.DoguSpec{DoguApiVersion: doguv3.DoguApiVersionV3}}
		running.Status.Stopped = true
		running.Status.Conditions = []metav1.Condition{{Type: doguv3.ConditionStopped, Status: metav1.ConditionTrue}}
		stopped := running.DeepCopy()
		stopped.Name = "stopped"
		stopped.Spec.Stopped = true
		deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "target", Name: "db"}}
		deployment.Spec.Replicas = ptr.To(int32(2))
		deployment.Status.Replicas = 2
		deployment.Status.ReadyReplicas = 2
		resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(running, stopped, deployment).Build()
		owners := []discovery.Owner{{Type: "dogu", Name: "running", Category: discovery.DoguV3}, {Type: "dogu", Name: "stopped", Category: discovery.DoguV3}}
		ref := discovery.ResourceRef{Kind: "Deployment", Name: "db"}
		control := NewTargetControl(resources, "target", nil, owners, discovery.Inventory{}, []discovery.Resource{{Owner: owners[0], Workloads: &[]discovery.ResourceWorkload{{ResourceRef: ref, DesiredReplicas: ptr.To(int32(2))}}}})
		ctx := t.Context()
		require.NoError(t, control.StopAll(ctx))
		check := func(name string, want bool) {
			var got doguv3.Dogu
			require.NoError(t, resources.Get(ctx, client.ObjectKey{Namespace: "target", Name: name}, &got))
			require.Equal(t, want, got.Spec.Stopped)
		}
		check("running", true)
		require.NoError(t, control.StartAll(ctx))
		check("running", false)
		check("stopped", true)
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(deployment), deployment))
		deployment.Status.ReadyReplicas = 1
		require.NoError(t, resources.Status().Update(ctx, deployment))
		require.ErrorContains(t, control.StartAll(ctx), "Deployment db")
	})
}

func TestTargetControlErrors(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: "demo", Category: discovery.DoguV2}
	dogu := &doguv3.Dogu{
		ObjectMeta: metav1.ObjectMeta{Name: owner.Name, Namespace: "target", UID: "original"},
		Spec:       doguv3.DoguSpec{Name: "INVALID", DoguNamespace: "official"},
	}
	resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dogu).Build()
	ctrl := NewTargetControl(resources, "target", NewDoguControl(nil, k8sfake.NewSimpleClientset().CoreV1().Pods("target")), []discovery.Owner{owner}, discovery.Inventory{}, nil)
	ctx := t.Context()
	require.NoError(t, ctrl.StopAll(ctx))
	require.NoError(t, resources.Delete(ctx, dogu))
	replacement := dogu.DeepCopy()
	replacement.ResourceVersion = ""
	replacement.UID = "replacement"
	replacement.Spec.Stopped = true
	require.NoError(t, resources.Create(ctx, replacement))
	require.ErrorContains(t, ctrl.StartAll(ctx), "dogu demo was replaced")
	require.NoError(t, resources.Delete(ctx, replacement))
	require.ErrorContains(t, ctrl.StopAll(ctx), "stop dogu demo")
}

func TestTargetControlWaitsForComponentStatefulSet(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, appsv1.AddToScheme(scheme))
	db := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "target"}}
	db.Spec.Replicas = ptr.To(int32(1))
	db.Status.Replicas = 1
	db.Status.ReadyReplicas = 1
	resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(db).Build()
	owner := discovery.Owner{Type: discovery.OwnerComponent, Name: "database", Category: discovery.Component}
	ref := discovery.ResourceRef{Kind: "StatefulSet", Name: db.Name}
	control := NewTargetControl(resources, "target", nil, []discovery.Owner{owner}, discovery.Inventory{},
		[]discovery.Resource{{Owner: owner, Workloads: &[]discovery.ResourceWorkload{{ResourceRef: ref, DesiredReplicas: ptr.To(int32(1))}}}})
	require.NoError(t, control.StopAll(t.Context()))
	require.NoError(t, control.StartAll(t.Context()))
	require.NoError(t, resources.Delete(t.Context(), db))
	require.ErrorContains(t, control.StartAll(t.Context()), "wait for restored StatefulSet db")
}
