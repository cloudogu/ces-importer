package configuration

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/cloudogu/ces-exporter/discovery"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type OwnerConfiguration struct {
	Resources  []Resource
	DoguValues *struct {
		Values       json.RawMessage
		MappedValues json.RawMessage
	}
}

type Resource struct {
	Kind, Name string
	Data       json.RawMessage
	BinaryData map[string][]byte
	Type       *corev1.SecretType
}

func ApplyOwner(ctx context.Context, target client.Client, namespace string, owner discovery.Owner, config OwnerConfiguration) error {
	if config.Resources == nil || (owner.Category == discovery.DoguV3) != (config.DoguValues != nil) {
		return fmt.Errorf("incomplete owner configuration")
	}
	for _, resource := range config.Resources {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error { return resource.apply(ctx, target, namespace) })
		if err != nil {
			return fmt.Errorf("%s %s: %s", resource.Kind, resource.Name, apierrors.ReasonForError(err))
		}
	}
	if config.DoguValues == nil {
		return nil
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var dogu doguv3.Dogu
		if err := target.Get(ctx, client.ObjectKey{Namespace: namespace, Name: owner.Name}, &dogu); err != nil {
			return err
		}
		if dogu.Spec.DoguApiVersion != doguv3.DoguApiVersionV3 {
			return fmt.Errorf("expected a V3 dogu")
		}
		// JSON Patch add replaces an entire member, including nested values and empty maps.
		ops := []map[string]any{{"op": "add", "path": "/metadata/resourceVersion", "value": dogu.ResourceVersion}}
		replace := func(field string, value json.RawMessage) {
			member := "/spec/" + field
			if len(value) == 0 {
				ops = append(ops, map[string]any{"op": "add", "path": member, "value": nil}, map[string]any{"op": "remove", "path": member})
			} else {
				ops = append(ops, map[string]any{"op": "add", "path": member, "value": value})
			}
		}
		replace("values", config.DoguValues.Values)
		replace("mappedValues", config.DoguValues.MappedValues)
		data, err := json.Marshal(ops)
		if err != nil {
			return err
		}
		return target.Patch(ctx, &dogu, client.RawPatch(types.JSONPatchType, data))
	})
	if err != nil {
		return fmt.Errorf("patch Dogu %s: %s", owner.Name, apierrors.ReasonForError(err))
	}
	return nil
}

func (r Resource) apply(ctx context.Context, target client.Client, namespace string) error {
	var obj client.Object
	switch r.Kind {
	case "ConfigMap":
		obj = &corev1.ConfigMap{}
	case "Secret":
		obj = &corev1.Secret{}
	default:
		return fmt.Errorf("unsupported resource kind")
	}
	key := client.ObjectKey{Namespace: namespace, Name: r.Name}
	err := target.Get(ctx, key, obj)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return err
	}
	obj.SetNamespace(namespace)
	obj.SetName(r.Name)
	switch v := obj.(type) {
	case *corev1.ConfigMap:
		v.Data = nil
		if err = json.Unmarshal(r.Data, &v.Data); err != nil {
			return err
		}
		v.BinaryData = r.BinaryData
	case *corev1.Secret:
		if r.Type == nil {
			return fmt.Errorf("missing secret type")
		}
		v.Data = nil
		if err = json.Unmarshal(r.Data, &v.Data); err != nil {
			return err
		}
		v.Type = *r.Type
	}
	if create {
		return target.Create(ctx, obj)
	}
	return target.Update(ctx, obj)
}
