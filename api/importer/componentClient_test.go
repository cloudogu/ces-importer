package importer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestComponentControlStopsAndRestoresSelectedWorkloads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		component, claim, template := componentResources()
		deployment := &appsv1.Deployment{ObjectMeta: componentWorkloadMetadata("database-app")}
		deployment.Spec.Replicas = ptr.To(int32(2))
		deployment.Spec.Template = template
		set := &appsv1.StatefulSet{ObjectMeta: componentWorkloadMetadata("database")}
		set.Spec.Replicas = ptr.To(int32(3))
		set.Spec.Template = template
		alreadyStopped := deployment.DeepCopy()
		alreadyStopped.Name = "database-stopped"
		alreadyStopped.Spec.Replicas = ptr.To(int32(0))
		unselected := deployment.DeepCopy()
		unselected.Name = "database-without-claim"
		unselected.Spec.Template.Spec.Volumes = nil
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "database-pod", Namespace: component.Namespace},
			Spec:       template.Spec,
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		}
		resources := newComponentTestClient(t, component, claim, deployment, set, alreadyStopped, unselected, pod)
		control := NewComponentControl(resources, component.Namespace)
		start := time.Now()
		go func() {
			// Give the first poll time to observe the pod still using the claim.
			time.Sleep(time.Second)
			assert.NoError(t, resources.Delete(ctx, pod))
		}()

		require.NoError(t, control.StopAll(ctx))
		require.Equal(t, stopPollInterval, time.Since(start))
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(deployment), deployment))
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(set), set))
		require.Zero(t, *deployment.Spec.Replicas)
		require.Zero(t, *set.Spec.Replicas)

		require.NoError(t, control.StopAll(ctx))
		require.NoError(t, control.StartAll(ctx))
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(deployment), deployment))
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(set), set))
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(alreadyStopped), alreadyStopped))
		require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(unselected), unselected))
		require.EqualValues(t, 2, *deployment.Spec.Replicas)
		require.EqualValues(t, 3, *set.Spec.Replicas)
		require.Zero(t, *alreadyStopped.Spec.Replicas)
		require.EqualValues(t, 2, *unselected.Spec.Replicas)
	})
}

func TestComponentControlPreservesPVCsWithDeleteOnScaleDown(t *testing.T) {
	ctx := context.Background()
	component, claim, template := componentResources()
	set := &appsv1.StatefulSet{ObjectMeta: componentWorkloadMetadata("database")}
	set.Spec.Replicas = ptr.To(int32(1))
	set.Spec.Template = template
	set.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}}
	set.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
		WhenScaled: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
	}
	resources := newComponentTestClient(t, component, claim, set)
	control := NewComponentControl(resources, component.Namespace)

	require.ErrorContains(t, control.StopAll(ctx), "scaling down would delete StatefulSet PVCs")
	require.NoError(t, resources.Get(ctx, client.ObjectKeyFromObject(set), set))
	require.EqualValues(t, 1, *set.Spec.Replicas)
}

func componentResources() (*componentv1.Component, *corev1.PersistentVolumeClaim, corev1.PodTemplateSpec) {
	component := &componentv1.Component{ObjectMeta: metav1.ObjectMeta{Name: "database", Namespace: "target"}}
	component.Spec.Name = component.Name
	component.Labels = map[string]string{"k8s.cloudogu.com/stateful-component": "true"}
	claim := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: "database-data", Namespace: component.Namespace,
			Labels: map[string]string{"k8s.cloudogu.com/backup-scope": "data"},
		},
	}
	template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
		Name:         "data",
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.Name}},
	}}}}
	return component, claim, template
}

func componentWorkloadMetadata(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: name, Namespace: "target",
		Labels: map[string]string{componentv1.ComponentNameLabelKey: "database"},
	}
}

func newComponentTestClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	builder := runtime.NewSchemeBuilder(componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme)
	require.NoError(t, builder.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}
