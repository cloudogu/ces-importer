package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/cloudogu/ces-exporter/discovery"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type ComponentControl struct {
	resources client.Client
	namespace string
	stopped   map[discovery.ResourceRef]stoppedComponentWorkload
}

type stoppedComponentWorkload struct {
	uid      types.UID
	replicas int32
}

func NewComponentControl(resources client.Client, namespace string) *ComponentControl {
	return &ComponentControl{
		resources: resources,
		namespace: namespace,
		stopped:   make(map[discovery.ResourceRef]stoppedComponentWorkload),
	}
}

// StopAll scales down all component workloads that use PVCs selected for migration,
// then waits for their controllers and pods to stop.
func (c *ComponentControl) StopAll(ctx context.Context) error {
	slog.Info("Stopping target components with PVCs selected for migration")
	inventory, err := discovery.New(c.resources).Inventory(ctx, c.namespace, discovery.WithCategories(discovery.Component))
	if err != nil {
		return fmt.Errorf("discover component PVCs in namespace %q: %w", c.namespace, err)
	}
	workloads, pvcNames := componentClaimResources(inventory.Claims)
	for workload := range workloads {
		if err := c.stopWorkload(ctx, workload); err != nil {
			return fmt.Errorf("stop %s %q in namespace %q: %w", workload.Kind, workload.Name, c.namespace, err)
		}
	}
	return waitForComponentResources(ctx, c.resources, c.namespace, workloads, pvcNames)
}

func (c *ComponentControl) stopWorkload(ctx context.Context, ref discovery.ResourceRef) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		workload, err := getComponentWorkload(ctx, c.resources, c.namespace, ref)
		if err != nil {
			return client.IgnoreNotFound(err)
		}
		replicas := ptr.Deref(*workload.replicas, 1)
		if replicas == 0 {
			return nil
		}
		if set, ok := workload.object.(*appsv1.StatefulSet); ok {
			policy := set.Spec.PersistentVolumeClaimRetentionPolicy
			if len(set.Spec.VolumeClaimTemplates) > 0 && policy != nil && policy.WhenScaled == appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
				return fmt.Errorf("scaling down would delete StatefulSet PVCs because its whenScaled policy is Delete")
			}
		}

		previous := stoppedComponentWorkload{uid: workload.object.GetUID(), replicas: replicas}
		err = c.updateReplicas(ctx, workload, 0)
		// Keep the initial replica count if a retry sees the same workload.
		// A transport error can occur after Kubernetes has already applied the patch.
		if !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err) {
			if saved, ok := c.stopped[ref]; !ok || saved.uid != previous.uid {
				c.stopped[ref] = previous
			}
		}
		return client.IgnoreNotFound(err)
	})
}

// StartAll restores the replica counts of workloads scaled down by StopAll.
func (c *ComponentControl) StartAll(ctx context.Context) error {
	var restoreErr error
	for ref, previous := range c.stopped {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			workload, err := getComponentWorkload(ctx, c.resources, c.namespace, ref)
			if err != nil {
				return client.IgnoreNotFound(err)
			}
			if workload.object.GetUID() != previous.uid || ptr.Deref(*workload.replicas, 1) != 0 {
				return nil
			}
			return client.IgnoreNotFound(c.updateReplicas(ctx, workload, previous.replicas))
		})
		if err != nil {
			restoreErr = errors.Join(restoreErr, fmt.Errorf("restore %s %q in namespace %q: %w", ref.Kind, ref.Name, c.namespace, err))
			continue
		}
		delete(c.stopped, ref)
	}
	return restoreErr
}

func (c *ComponentControl) updateReplicas(ctx context.Context, workload componentWorkload, replicas int32) error {
	original, ok := workload.object.DeepCopyObject().(client.Object)
	if !ok {
		return fmt.Errorf("copy workload %q: expected client.Object", workload.object.GetName())
	}
	*workload.replicas = ptr.To(replicas)
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	return c.resources.Patch(ctx, workload.object, patch)
}

func componentClaimResources(claims []discovery.Claim) (sets.Set[discovery.ResourceRef], sets.Set[string]) {
	pvcNames := sets.New[string]()
	workloads := sets.New[discovery.ResourceRef]()
	for _, claim := range claims {
		if claim.OwnerType != discovery.OwnerComponent {
			continue
		}
		pvcNames.Insert(claim.PVCName)
		for _, usage := range claim.Workloads {
			workloads.Insert(usage.Workload)
		}
	}
	return workloads, pvcNames
}

// WaitForComponentClaims checks that the workloads using the supplied component
// PVCs are stopped before submitting a job that mounts those claims.
func WaitForComponentClaims(ctx context.Context, resources client.Reader, namespace string, claims []discovery.Claim) error {
	workloads, pvcNames := componentClaimResources(claims)
	return waitForComponentResources(ctx, resources, namespace, workloads, pvcNames)
}

func waitForComponentResources(ctx context.Context, resources client.Reader, namespace string, workloads sets.Set[discovery.ResourceRef], pvcNames sets.Set[string]) error {
	if pvcNames.Len() == 0 {
		return nil
	}

	var blocker string
	err := wait.PollUntilContextTimeout(ctx, stopPollInterval, stopTimeout, true, func(ctx context.Context) (bool, error) {
		var err error
		blocker, err = findActiveComponentResource(ctx, resources, namespace, workloads, pvcNames)
		if blocker != "" {
			slog.Debug("Waiting for target components to stop", "namespace", namespace, "resource", blocker)
		}
		return blocker == "" && err == nil, err
	})
	if err != nil {
		if blocker != "" {
			return fmt.Errorf("waiting for target components to stop in namespace %q (%s): %w", namespace, blocker, err)
		}
		return fmt.Errorf("waiting for target components to stop in namespace %q: %w", namespace, err)
	}
	return nil
}

func findActiveComponentResource(ctx context.Context, resources client.Reader, namespace string, workloads sets.Set[discovery.ResourceRef], pvcNames sets.Set[string]) (string, error) {
	for ref := range workloads {
		workload, err := getComponentWorkload(ctx, resources, namespace, ref)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("check %s %q: %w", ref.Kind, ref.Name, err)
		}
		if ptr.Deref(*workload.replicas, 1) != 0 || workload.currentReplicas != 0 || workload.observedGeneration < workload.object.GetGeneration() {
			return fmt.Sprintf("%s %q still has replicas or has not yet reconciled scale-down", ref.Kind, ref.Name), nil
		}
	}

	// Check PVC references directly so unlabeled or terminating pods also block the job.
	var pods corev1.PodList
	if err := resources.List(ctx, &pods, client.InNamespace(namespace)); err != nil {
		return "", fmt.Errorf("list pods using component PVCs: %w", err)
	}
	for _, pod := range pods.Items {
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if slices.ContainsFunc(pod.Spec.Volumes, func(volume corev1.Volume) bool {
			return volume.PersistentVolumeClaim != nil && pvcNames.Has(volume.PersistentVolumeClaim.ClaimName)
		}) {
			return fmt.Sprintf("pod %q is still using a component PVC", pod.Name), nil
		}
	}
	return "", nil
}

type componentWorkload struct {
	object             client.Object
	replicas           **int32
	currentReplicas    int32
	observedGeneration int64
}

func getComponentWorkload(ctx context.Context, resources client.Reader, namespace string, ref discovery.ResourceRef) (componentWorkload, error) {
	key := client.ObjectKey{Namespace: namespace, Name: ref.Name}
	switch ref.Kind {
	case "Deployment":
		var deployment appsv1.Deployment
		if err := resources.Get(ctx, key, &deployment); err != nil {
			return componentWorkload{}, err
		}
		return componentWorkload{&deployment, &deployment.Spec.Replicas, deployment.Status.Replicas, deployment.Status.ObservedGeneration}, nil
	case "StatefulSet":
		var statefulSet appsv1.StatefulSet
		if err := resources.Get(ctx, key, &statefulSet); err != nil {
			return componentWorkload{}, err
		}
		return componentWorkload{&statefulSet, &statefulSet.Spec.Replicas, statefulSet.Status.Replicas, statefulSet.Status.ObservedGeneration}, nil
	default:
		return componentWorkload{}, fmt.Errorf("unsupported workload kind %q", ref.Kind)
	}
}
