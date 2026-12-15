package main

import (
	"context"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestCreateMountPodCreatesOnlyAStandalonePodWithWritablePVCs(t *testing.T) {
	ctx := context.Background()
	metadata := metav1.ObjectMeta{Name: "jenkins", Namespace: "ecosystem"}
	dogu := &doguv3.Dogu{ObjectMeta: metadata, Spec: doguv3.DoguSpec{Name: "official/jenkins", DoguApiVersion: doguv3.DoguApiVersionV2}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metadata}
	resources := newTestClient(t, dogu, pvc)

	require.NoError(t, createMountPod(ctx, resources, "ecosystem", "/custom-data"))
	var pod corev1.Pod
	require.NoError(t, resources.Get(ctx, client.ObjectKey{Name: podName, Namespace: "ecosystem"}, &pod))
	require.Empty(t, pod.OwnerReferences)
	require.Nil(t, pod.Spec.ActiveDeadlineSeconds)
	require.Len(t, pod.Spec.Volumes, 1)
	require.Equal(t, "jenkins", pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName)
	require.False(t, pod.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly)
	require.Equal(t, []corev1.VolumeMount{{Name: "jenkins-data", MountPath: "/custom-data/jenkins"}}, pod.Spec.Containers[0].VolumeMounts)

	var jobs batchv1.JobList
	require.NoError(t, resources.List(ctx, &jobs, client.InNamespace("ecosystem")))
	require.Empty(t, jobs.Items)
	require.True(t, apierrors.IsAlreadyExists(createMountPod(ctx, resources, "ecosystem", "/custom-data")))
}

func TestCreateMountPodReportsMissingClaims(t *testing.T) {
	ctx := context.Background()
	resources := newTestClient(t)
	require.ErrorContains(t, createMountPod(ctx, resources, "ecosystem", "/data"), "discovery selected no PVCs")
	require.ErrorContains(t, createMountPod(ctx, resources, "", "/data"), "discover target PVCs")
	var pods corev1.PodList
	require.NoError(t, resources.List(ctx, &pods, client.InNamespace("ecosystem")))
	require.Empty(t, pods.Items)
}

func newTestClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	builder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme, batchv1.AddToScheme)
	require.NoError(t, builder.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}
