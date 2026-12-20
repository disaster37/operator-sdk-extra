package ssa

import (
	"context"
	"errors"

	"github.com/google/go-cmp/cmp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const lastAppliedConfigAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// DryRunApply performs an SSA apply with DryRunAll to get the predicted object
// from the API server without persisting changes. The input obj is deep-copied
// to avoid mutation.
func DryRunApply(ctx context.Context, c client.Client, obj client.Object, fieldManager string) (*unstructured.Unstructured, error) {
	copiedObj, ok := obj.DeepCopyObject().(client.Object)
	if !ok {
		return nil, errors.New("DeepCopyObject did not return a client.Object")
	}
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(copiedObj)
	if err != nil {
		return nil, err
	}
	predicted := &unstructured.Unstructured{Object: u}
	predicted.SetManagedFields(nil)
	predicted.SetResourceVersion("")

	//nolint:staticcheck
	if err := c.Patch(ctx, predicted, client.Apply, client.DryRunAll, client.FieldOwner(fieldManager), client.ForceOwnership); err != nil {
		return nil, err
	}

	return predicted, nil
}

// normalizeMap strips API-server-generated fields and the last-applied-configuration
// annotation from a raw unstructured map, allowing two objects to be meaningfully
// compared with cmp.Diff. It mutates the map in place.
func normalizeMap(obj map[string]interface{}) {
	unstructured.RemoveNestedField(obj, "metadata", "managedFields")
	unstructured.RemoveNestedField(obj, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(obj, "metadata", "generation")
	unstructured.RemoveNestedField(obj, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(obj, "metadata", "uid")
	unstructured.RemoveNestedField(obj, "status")

	// Strip last-applied-configuration annotation. GetAnnotations returns a
	// copy, so we work directly on the nested field.
	if annRaw, found, _ := unstructured.NestedFieldNoCopy(obj, "metadata", "annotations"); found {
		if ann, ok := annRaw.(map[string]interface{}); ok {
			delete(ann, lastAppliedConfigAnnotation)
			if len(ann) == 0 {
				unstructured.RemoveNestedField(obj, "metadata", "annotations")
			}
		}
	}
}

// Normalize applies normalizeMap to an unstructured object.
func Normalize(u *unstructured.Unstructured) {
	normalizeMap(u.Object)
}

// IsObjectDiff compares current and predicted objects after normalization.
// The predicted parameter should come from DryRunApply.
// It never mutates the current object: the raw map is deep-copied first,
// because the converter returns the underlying map for
// *unstructured.Unstructured inputs.
func IsObjectDiff(current client.Object, predicted *unstructured.Unstructured) (changed bool, human string, err error) {
	cu, err := runtime.DefaultUnstructuredConverter.ToUnstructured(current)
	if err != nil {
		return false, "", err
	}
	// The converter returns the underlying map for *unstructured.Unstructured
	// inputs, so copy before normalizing to keep the caller's object untouched.
	cu = runtime.DeepCopyJSON(cu)
	normalizeMap(cu)
	normalizeMap(predicted.Object)

	diff := cmp.Diff(cu, predicted.Object)
	if diff == "" {
		return false, "", nil
	}
	return true, diff, nil
}

// IsLocalDiff compares expected and current objects locally (no API call) after
// normalization. Unlike IsObjectDiff it also strips apiVersion/kind, so expected
// objects built with an explicit TypeMeta compare equal to current objects fetched
// from the API (whose TypeMeta may be empty). It never mutates its inputs.
//
// It is meant as a cheap pre-filter in front of an SSA dry-run: when it reports no
// change, a dry-run PATCH would also report no change, except when a mutating
// admission webhook or server-side defaulting alters the object server-side. Callers
// that need to catch that residual drift must force a real dry-run periodically.
func IsLocalDiff(expected, current client.Object) (changed bool, human string, err error) {
	eu, err := runtime.DefaultUnstructuredConverter.ToUnstructured(expected)
	if err != nil {
		return false, "", err
	}
	cu, err := runtime.DefaultUnstructuredConverter.ToUnstructured(current)
	if err != nil {
		return false, "", err
	}
	// The converter returns the underlying map for *unstructured.Unstructured
	// inputs, so copy before normalizing to keep the inputs untouched.
	eu = runtime.DeepCopyJSON(eu)
	cu = runtime.DeepCopyJSON(cu)
	normalizeMap(eu)
	normalizeMap(cu)
	delete(eu, "apiVersion")
	delete(eu, "kind")
	delete(cu, "apiVersion")
	delete(cu, "kind")

	diff := cmp.Diff(eu, cu)
	if diff == "" {
		return false, "", nil
	}
	return true, diff, nil
}
