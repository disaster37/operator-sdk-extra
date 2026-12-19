package multiphase

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// recordingClient wraps a client.Client and counts dry-run apply PATCHes.
type recordingClient struct {
	client.Client
	mu            sync.Mutex
	dryRunPatches int
	patchErr      error
}

func (r *recordingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	po := &client.PatchOptions{}
	po.ApplyOptions(opts)

	r.mu.Lock()
	if slices.Contains(po.DryRun, metav1.DryRunAll) {
		r.dryRunPatches++
	}
	patchErr := r.patchErr
	r.mu.Unlock()

	if patchErr != nil {
		return patchErr
	}
	return r.Client.Patch(ctx, obj, patch, opts...)
}

func (r *recordingClient) dryRunCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dryRunPatches
}

// recordingDiffMetrics records the callback invocations.
type recordingDiffMetrics struct {
	skipped   []ObjectKey
	performed []ObjectKey
}

func (m *recordingDiffMetrics) DryRunSkipped(k ObjectKey)   { m.skipped = append(m.skipped, k) }
func (m *recordingDiffMetrics) DryRunPerformed(k ObjectKey) { m.performed = append(m.performed, k) }

// badDiffObject is a client.Object that cannot be converted to unstructured.
type badDiffObject struct {
	metav1.TypeMeta
	metav1.ObjectMeta
	C chan int
}

func (o *badDiffObject) DeepCopyObject() runtime.Object {
	out := *o
	return &out
}

func newDiffConfigMap(name string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "ConfigMap",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
		},
		Data: map[string]string{"key": "value"},
	}
}

func newDiffTestClient(t *testing.T, current ...client.Object) *recordingClient {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	return &recordingClient{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(current...).Build(),
	}
}

// newDiffTestObjects returns 2 matched (unchanged) objects, 1 create and 1 orphan.
func newDiffTestObjects() (expected, current []*corev1.ConfigMap) {
	cm1 := newDiffConfigMap("matched-1")
	cm2 := newDiffConfigMap("matched-2")
	orphan := newDiffConfigMap("orphan")
	toCreate := newDiffConfigMap("to-create")

	current = []*corev1.ConfigMap{cm1, cm2, orphan}
	expected = []*corev1.ConfigMap{cm1.DeepCopy(), cm2.DeepCopy(), toCreate}

	return expected, current
}

func TestClassifyObjectsBackwardCompat(t *testing.T) {
	expected, current := newDiffTestObjects()
	c := newDiffTestClient(t, toObjects(current)...)

	creates, updates, deletes, diffStrs, err := ClassifyObjects(context.Background(), c, expected, current, "test-manager", true)
	require.NoError(t, err)

	// One dry-run per matched object, as before the pre-filter existed.
	assert.Equal(t, 2, c.dryRunCount())
	require.Len(t, creates, 1)
	assert.Equal(t, "to-create", creates[0].GetName())
	assert.Empty(t, updates)
	require.Len(t, deletes, 1)
	assert.Equal(t, "orphan", deletes[0].GetName())
	assert.Len(t, diffStrs, 2)
}

func TestClassifyObjectsWithOptionsNoDriftChecker(t *testing.T) {
	expected, current := newDiffTestObjects()
	c := newDiffTestClient(t, toObjects(current)...)

	creates, updates, deletes, diffStrs, err := ClassifyObjectsWithOptions(
		context.Background(), c, expected, current, "test-manager", true, ClassifyObjectsOptions{},
	)
	require.NoError(t, err)

	assert.Equal(t, 2, c.dryRunCount())
	require.Len(t, creates, 1)
	assert.Equal(t, "to-create", creates[0].GetName())
	assert.Empty(t, updates)
	require.Len(t, deletes, 1)
	assert.Equal(t, "orphan", deletes[0].GetName())
	assert.Len(t, diffStrs, 2)
}

func TestClassifyObjectsPreFilterSkipsDryRun(t *testing.T) {
	expected, current := newDiffTestObjects()
	c := newDiffTestClient(t, toObjects(current)...)
	metrics := &recordingDiffMetrics{}
	opts := ClassifyObjectsOptions{
		DriftChecker: NewCountingDriftChecker(2),
		Metrics:      metrics,
	}

	// First call: the local pre-filter reports no drift, so no API call at all.
	_, updates, _, _, err := ClassifyObjectsWithOptions(context.Background(), c, expected, current, "test-manager", true, opts)
	require.NoError(t, err)
	assert.Equal(t, 0, c.dryRunCount())
	assert.Len(t, metrics.skipped, 2)
	assert.Empty(t, metrics.performed)
	assert.Empty(t, updates)

	// Second call: the drift checker forces a real dry-run for both keys.
	_, updates, _, _, err = ClassifyObjectsWithOptions(context.Background(), c, expected, current, "test-manager", true, opts)
	require.NoError(t, err)
	assert.Equal(t, 2, c.dryRunCount())
	assert.Len(t, metrics.skipped, 2)
	assert.Len(t, metrics.performed, 2)
	assert.Empty(t, updates, "the fake dry-run returns the submitted object, so nothing changed")
}

func TestClassifyObjectsPreFilterLocalDrift(t *testing.T) {
	current := newDiffConfigMap("matched")
	expected := current.DeepCopy()
	expected.Data["key"] = "different"

	c := newDiffTestClient(t, current)
	metrics := &recordingDiffMetrics{}
	opts := ClassifyObjectsOptions{
		DriftChecker: NewCountingDriftChecker(100),
		Metrics:      metrics,
	}

	_, updates, _, diffStrs, err := ClassifyObjectsWithOptions(
		context.Background(), c, []*corev1.ConfigMap{expected}, []*corev1.ConfigMap{current}, "test-manager", true, opts,
	)
	require.NoError(t, err)

	// The local pre-filter detected the drift: the real dry-run still runs so the
	// human readable diff is computed as before.
	assert.Equal(t, 1, c.dryRunCount())
	assert.Len(t, metrics.performed, 1)
	assert.Empty(t, metrics.skipped)
	require.Len(t, updates, 1)
	assert.Equal(t, "matched", updates[0].GetName())
	require.Len(t, diffStrs, 1)
	assert.Contains(t, diffStrs[0], "Update object 'matched'")
}

func TestClassifyObjectsDriftCheckerIntervalOne(t *testing.T) {
	for _, interval := range []uint64{0, 1} {
		expected, current := newDiffTestObjects()
		c := newDiffTestClient(t, toObjects(current)...)
		metrics := &recordingDiffMetrics{}
		opts := ClassifyObjectsOptions{
			DriftChecker: NewCountingDriftChecker(interval),
			Metrics:      metrics,
		}

		_, _, _, _, err := ClassifyObjectsWithOptions(context.Background(), c, expected, current, "test-manager", true, opts)
		require.NoError(t, err)

		assert.Equal(t, 2, c.dryRunCount(), "interval %d must force a dry-run every time", interval)
		assert.Len(t, metrics.performed, 2)
		assert.Empty(t, metrics.skipped)
	}
}

func TestClassifyObjectsDryRunFalseIgnoresPreFilter(t *testing.T) {
	expected, current := newDiffTestObjects()
	c := newDiffTestClient(t, toObjects(current)...)
	metrics := &recordingDiffMetrics{}
	opts := ClassifyObjectsOptions{
		DriftChecker: NewCountingDriftChecker(100),
		Metrics:      metrics,
	}

	creates, updates, deletes, diffStrs, err := ClassifyObjectsWithOptions(
		context.Background(), c, expected, current, "test-manager", false, opts,
	)
	require.NoError(t, err)

	assert.Equal(t, 0, c.dryRunCount())
	assert.Empty(t, metrics.skipped)
	assert.Empty(t, metrics.performed)
	require.Len(t, creates, 1)
	assert.Len(t, updates, 2)
	require.Len(t, deletes, 1)
	assert.Len(t, diffStrs, 4)
}

func TestClassifyObjectsDryRunPatchError(t *testing.T) {
	expected, current := newDiffTestObjects()
	c := newDiffTestClient(t, toObjects(current)...)
	c.patchErr = assert.AnError
	metrics := &recordingDiffMetrics{}

	creates, updates, deletes, diffStrs, err := ClassifyObjectsWithOptions(
		context.Background(), c, expected, current, "test-manager", true,
		ClassifyObjectsOptions{Metrics: metrics},
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Error when dry-run apply object")
	assert.Nil(t, creates)
	assert.Nil(t, updates)
	assert.Nil(t, deletes)
	assert.Nil(t, diffStrs)
	assert.Empty(t, metrics.performed, "a failed dry-run reports nothing")
}

func TestClassifyObjectsLocalDiffError(t *testing.T) {
	expected := &badDiffObject{ObjectMeta: metav1.ObjectMeta{Name: "bad", Namespace: "default"}}
	current := &badDiffObject{ObjectMeta: metav1.ObjectMeta{Name: "bad", Namespace: "default"}}
	c := newDiffTestClient(t)
	metrics := &recordingDiffMetrics{}

	creates, updates, deletes, diffStrs, err := ClassifyObjectsWithOptions(
		context.Background(), c, []*badDiffObject{expected}, []*badDiffObject{current}, "test-manager", true,
		ClassifyObjectsOptions{DriftChecker: NewCountingDriftChecker(100), Metrics: metrics},
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Error when computing local diff for object 'bad'")
	assert.Nil(t, creates)
	assert.Nil(t, updates)
	assert.Nil(t, deletes)
	assert.Nil(t, diffStrs)
	assert.Empty(t, metrics.skipped)
	assert.Empty(t, metrics.performed)
}

func TestClassifyObjectsIsObjectDiffError(t *testing.T) {
	// The local pre-filter is disabled (no DriftChecker): the expected object
	// converts and dry-run applies fine, but the current object cannot be
	// converted, so IsObjectDiff fails inside the classification.
	current := &badDiffObject{ObjectMeta: metav1.ObjectMeta{Name: "bad", Namespace: "default"}}
	expected := newDiffConfigMap("bad")
	c := newDiffTestClient(t)

	creates, updates, deletes, diffStrs, err := ClassifyObjectsWithOptions(
		context.Background(), c, []client.Object{expected}, []client.Object{current}, "test-manager", true,
		ClassifyObjectsOptions{},
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Error when computing diff for object 'bad'")
	assert.Nil(t, creates)
	assert.Nil(t, updates)
	assert.Nil(t, deletes)
	assert.Nil(t, diffStrs)
}

func TestCountingDriftChecker(t *testing.T) {
	keyA := ObjectKey{Namespace: "default", Name: "a"}
	keyB := ObjectKey{Namespace: "default", Name: "b"}

	t.Run("forces every interval-th call per key", func(t *testing.T) {
		checker := NewCountingDriftChecker(3)

		assert.False(t, checker.ForceDryRun(keyA))
		assert.False(t, checker.ForceDryRun(keyA))
		assert.True(t, checker.ForceDryRun(keyA))
		assert.False(t, checker.ForceDryRun(keyA))
		assert.False(t, checker.ForceDryRun(keyA))
		assert.True(t, checker.ForceDryRun(keyA))
	})

	t.Run("keys are counted independently", func(t *testing.T) {
		checker := NewCountingDriftChecker(2)

		assert.False(t, checker.ForceDryRun(keyA))
		assert.False(t, checker.ForceDryRun(keyB))
		assert.True(t, checker.ForceDryRun(keyA))
		assert.True(t, checker.ForceDryRun(keyB))
	})

	t.Run("interval zero always forces", func(t *testing.T) {
		checker := NewCountingDriftChecker(0)

		assert.True(t, checker.ForceDryRun(keyA))
		assert.True(t, checker.ForceDryRun(keyA))
	})

	t.Run("is safe for concurrent use", func(t *testing.T) {
		const (
			workers = 50
			calls   = 100
			key     = "concurrent"
		)

		checker := NewCountingDriftChecker(2)

		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			forced int
		)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range calls {
					if checker.ForceDryRun(ObjectKey{Namespace: "default", Name: key}) {
						mu.Lock()
						forced++
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()

		assert.Equal(t, workers*calls/2, forced)
	})
}

func TestNopDiffMetrics(t *testing.T) {
	var m DiffMetrics = NopDiffMetrics{}

	assert.NotPanics(t, func() {
		m.DryRunSkipped(ObjectKey{Namespace: "default", Name: "test"})
		m.DryRunPerformed(ObjectKey{Namespace: "default", Name: "test"})
	})
}

func toObjects[T client.Object](objects []T) []client.Object {
	out := make([]client.Object, 0, len(objects))
	for _, o := range objects {
		out = append(out, o)
	}
	return out
}
