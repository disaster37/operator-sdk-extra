package multiphase_test

import (
	"context"

	"github.com/disaster37/operator-sdk-extra/v3/pkg/controller/multiphase"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// envtestDiffMetrics counts the classification callbacks.
type envtestDiffMetrics struct {
	skipped   int
	performed int
}

func (m *envtestDiffMetrics) DryRunSkipped(multiphase.ObjectKey)   { m.skipped++ }
func (m *envtestDiffMetrics) DryRunPerformed(multiphase.ObjectKey) { m.performed++ }

// TestClassifyObjectsWithDriftChecker validates the local drift pre-filter against
// a real kube-apiserver: the local verdict must match the server side SSA dry-run.
func (t *ControllerMultiphaseTestSuite) TestClassifyObjectsWithDriftChecker() {
	ctx := context.Background()

	// Unstructured objects are used because SSA applies require apiVersion/kind,
	// which the typed client leaves empty on objects read back from the API server.
	current := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]interface{}{
			"name":      "drift-check",
			"namespace": "default",
		},
		"data": map[string]interface{}{"key": "value"},
	}}
	require.NoError(t.T(), t.k8sClient.Create(ctx, current))
	t.T().Cleanup(func() {
		_ = t.k8sClient.Delete(context.Background(), current)
	})

	expected := current.DeepCopy()

	metrics := &envtestDiffMetrics{}
	opts := multiphase.ClassifyObjectsOptions{
		DriftChecker: multiphase.NewCountingDriftChecker(2),
		Metrics:      metrics,
	}

	// First call: the local pre-filter reports no drift, so the dry-run is skipped.
	creates, updates, deletes, _, err := multiphase.ClassifyObjectsWithOptions(
		ctx, t.k8sClient, []*unstructured.Unstructured{expected}, []*unstructured.Unstructured{current}, "test-manager", true, opts,
	)
	require.NoError(t.T(), err)
	assert.Empty(t.T(), creates)
	assert.Empty(t.T(), updates)
	assert.Empty(t.T(), deletes)
	assert.Equal(t.T(), 1, metrics.skipped)
	assert.Equal(t.T(), 0, metrics.performed)

	// Second call: the drift checker forces a real dry-run against the API server.
	_, updates, _, _, err = multiphase.ClassifyObjectsWithOptions(
		ctx, t.k8sClient, []*unstructured.Unstructured{expected}, []*unstructured.Unstructured{current}, "test-manager", true, opts,
	)
	require.NoError(t.T(), err)
	assert.Empty(t.T(), updates, "the server side dry-run must agree with the local pre-filter")
	assert.Equal(t.T(), 1, metrics.skipped)
	assert.Equal(t.T(), 1, metrics.performed)

	// Third call: a real drift is detected and classified as an update.
	changed := expected.DeepCopy()
	require.NoError(t.T(), unstructured.SetNestedField(changed.Object, "different", "data", "key"))
	_, updates, _, diffStrs, err := multiphase.ClassifyObjectsWithOptions(
		ctx, t.k8sClient, []*unstructured.Unstructured{changed}, []*unstructured.Unstructured{current}, "test-manager", true, opts,
	)
	require.NoError(t.T(), err)
	require.Len(t.T(), updates, 1)
	require.Len(t.T(), diffStrs, 1)
	assert.Contains(t.T(), diffStrs[0], "Update object 'drift-check'")
	assert.Equal(t.T(), 2, metrics.performed)
}
