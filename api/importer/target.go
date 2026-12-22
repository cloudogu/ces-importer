package importer

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudogu/ces-exporter/discovery"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TargetControl belongs to one run. The coordinator restores components before
// calling StartAll, so dogus and components can become ready together.
type TargetControl struct {
	resources client.Client
	namespace string
	legacy    *DoguControl
	owners    []discovery.Owner
	stopped   map[string]types.UID
	replicas  map[discovery.ResourceRef]int32
}

func NewTargetControl(resources client.Client, namespace string, legacy *DoguControl, owners []discovery.Owner, inventory discovery.Inventory, targets []discovery.Resource) *TargetControl {
	c := &TargetControl{resources: resources, namespace: namespace, legacy: legacy, owners: owners, stopped: map[string]types.UID{}, replicas: map[discovery.ResourceRef]int32{}}
	for _, owner := range owners {
		for _, claim := range inventory.ClaimsOf(owner) {
			for _, usage := range claim.Workloads {
				c.replicas[usage.Workload] = usage.DesiredReplicas
			}
		}
		for _, target := range targets {
			if owner == target.Owner && target.Workloads != nil {
				for _, work := range *target.Workloads {
					c.replicas[work.ResourceRef] = ptr.Deref(work.DesiredReplicas, 0)
				}
			}
		}
	}
	return c
}

func (c *TargetControl) setStopped(ctx context.Context, name string, stop bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var d doguv3.Dogu
		if err := c.resources.Get(ctx, client.ObjectKey{Namespace: c.namespace, Name: name}, &d); err != nil {
			return err
		}
		if !stop && c.stopped[name] != d.UID {
			return fmt.Errorf("dogu %s was replaced", name)
		}
		if d.Spec.Stopped == stop {
			return nil
		}
		before := d.DeepCopy()
		d.Spec.Stopped = stop
		err := c.resources.Patch(ctx, &d, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		if stop && !apierrors.IsConflict(err) && !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err) {
			c.stopped[name] = d.UID
		}
		return err
	})
}

func (c *TargetControl) StopAll(ctx context.Context) error {
	for _, o := range c.owners {
		if o.Type == discovery.OwnerDogu {
			if err := c.setStopped(ctx, o.Name, true); err != nil {
				return fmt.Errorf("stop dogu %s: %w", o.Name, err)
			}
		}
	}
	for _, o := range c.owners {
		if o.Type != discovery.OwnerDogu {
			continue
		}
		err := wait.PollUntilContextTimeout(ctx, stopPollInterval, stopTimeout, true, func(ctx context.Context) (bool, error) {
			var d doguv3.Dogu
			if err := c.resources.Get(ctx, client.ObjectKey{Namespace: c.namespace, Name: o.Name}, &d); err != nil {
				return false, err
			}
			if o.Category == discovery.DoguV2 {
				name := d.Spec.Name
				if d.Spec.DoguNamespace != "" {
					name = d.Spec.DoguNamespace + "/" + name
				}
				return true, c.legacy.waitForDoguPodsTerminated(ctx, name)
			}
			condition := meta.FindStatusCondition(d.Status.Conditions, doguv3.ConditionStopped)
			return d.Status.Stopped && condition != nil && condition.Status == metav1.ConditionTrue && condition.ObservedGeneration >= d.Generation, nil
		})
		if err != nil {
			return fmt.Errorf("wait for dogu %s to stop: %w", o.Name, err)
		}
	}
	return nil
}

func (c *TargetControl) StartAll(ctx context.Context) error {
	var result error
	for name := range c.stopped {
		if err := c.setStopped(ctx, name, false); err != nil {
			result = errors.Join(result, fmt.Errorf("restore dogu %s: %w", name, err))
		}
	}
	if result != nil {
		return result
	}
	var pending discovery.ResourceRef
	err := wait.PollUntilContextTimeout(ctx, stopPollInterval, stopTimeout, true, func(ctx context.Context) (bool, error) {
		for ref, count := range c.replicas {
			pending = ref
			workload, err := getComponentWorkload(ctx, c.resources, c.namespace, ref)
			if err != nil {
				return false, err
			}
			var ready int32
			switch w := workload.object.(type) {
			case *appsv1.Deployment:
				ready = w.Status.ReadyReplicas
			case *appsv1.StatefulSet:
				ready = w.Status.ReadyReplicas
			}
			if ptr.Deref(*workload.replicas, 1) != count || workload.currentReplicas != count || ready != count || workload.observedGeneration < workload.object.GetGeneration() {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("wait for restored %s %s: %w", pending.Kind, pending.Name, err)
	}
	return nil
}
