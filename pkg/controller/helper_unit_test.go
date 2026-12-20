package controller

import (
	"context"
	"errors"
	"testing"

	"github.com/disaster37/operator-sdk-extra/v3/pkg/object"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEnsureNetworkPolicyForWebhook(t *testing.T) {
	scheme := runtime.NewScheme()
	err := clientgoscheme.AddToScheme(scheme)
	require.NoError(t, err)

	labels := map[string]string{"app": "test"}
	podSelectors := map[string]string{"app": "test-pod"}

	t.Run("create network policy when it does not exist", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())

		err := EnsureNetworkPolicyForWebhook(context.Background(), c, logger, "test-ns", labels, podSelectors)
		assert.NoError(t, err)

		np := &networkv1.NetworkPolicy{}
		err = c.Get(context.Background(), types.NamespacedName{Namespace: "test-ns", Name: "allow-webhook-access-from-any"}, np)
		assert.NoError(t, err)
		assert.Equal(t, "test-ns", np.Namespace)
		assert.Equal(t, labels, np.Labels)
		assert.Equal(t, podSelectors, np.Spec.PodSelector.MatchLabels)
	})

	t.Run("update succeeds when network policy exists with different spec", func(t *testing.T) {
		existingNP := &networkv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "test-ns",
				Name:      "allow-webhook-access-from-any",
				Labels:    labels,
			},
			Spec: networkv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{"old": "selector"},
				},
			},
		}
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existingNP).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())

		err := EnsureNetworkPolicyForWebhook(context.Background(), c, logger, "test-ns", labels, podSelectors)
		assert.NoError(t, err)
	})
}

// recordingStatusMetrics counts status update callbacks.
type recordingStatusMetrics struct {
	skipped, performed int
}

func (m *recordingStatusMetrics) StatusUpdateSkipped()   { m.skipped++ }
func (m *recordingStatusMetrics) StatusUpdatePerformed() { m.performed++ }

// failingStatusClient is a client.Client whose status sub-resource update always fails.
type failingStatusClient struct {
	client.Client
}

func (f failingStatusClient) Status() client.StatusWriter { return failingStatusWriter{} }

type failingStatusWriter struct {
	client.StatusWriter
}

func (failingStatusWriter) Update(_ context.Context, _ client.Object, _ ...client.SubResourceUpdateOption) error {
	return errors.New("status update failed")
}

// nilStatusObject is a client.Object whose Status field is a nil interface.
type nilStatusObject struct {
	metav1.TypeMeta
	metav1.ObjectMeta
	Status object.ObjectStatus
}

func (o *nilStatusObject) DeepCopyObject() runtime.Object {
	if o == nil {
		return nil
	}
	out := *o
	return &out
}

func newPodStatusClient(t *testing.T) (client.Client, *corev1.Pod) {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "default",
		},
	}
	pod.Status.Phase = corev1.PodRunning

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(pod).
		WithStatusSubresource(&corev1.Pod{}).
		Build()

	// Re-read it so the object carries the resourceVersion stored by the fake client.
	fetched := &corev1.Pod{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "test"}, fetched))

	return c, fetched
}

func TestDeferStatusUpdateWithMetricsPerformed(t *testing.T) {
	c, pod := newPodStatusClient(t)
	logger := logrus.NewEntry(logrus.New())
	metrics := &recordingStatusMetrics{}

	deferred, err := DeferStatusUpdate(context.Background(), c, pod, logger, WithStatusUpdateMetrics(metrics))
	require.NoError(t, err)

	pod.Status.Message = "changed"

	require.NoError(t, deferred())
	assert.Equal(t, 1, metrics.performed)
	assert.Equal(t, 0, metrics.skipped)

	got := &corev1.Pod{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "test"}, got))
	assert.Equal(t, "changed", got.Status.Message)
}

func TestDeferStatusUpdateWithMetricsSkipped(t *testing.T) {
	c, pod := newPodStatusClient(t)
	logger := logrus.NewEntry(logrus.New())
	metrics := &recordingStatusMetrics{}

	deferred, err := DeferStatusUpdate(context.Background(), c, pod, logger, WithStatusUpdateMetrics(metrics))
	require.NoError(t, err)

	require.NoError(t, deferred())
	assert.Equal(t, 0, metrics.performed)
	assert.Equal(t, 1, metrics.skipped)
}

func TestDeferStatusUpdateNoMetrics(t *testing.T) {
	logger := logrus.NewEntry(logrus.New())

	t.Run("changed status is updated", func(t *testing.T) {
		c, pod := newPodStatusClient(t)

		deferred, err := DeferStatusUpdate(context.Background(), c, pod, logger)
		require.NoError(t, err)

		pod.Status.Message = "changed"

		require.NoError(t, deferred())

		got := &corev1.Pod{}
		require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "test"}, got))
		assert.Equal(t, "changed", got.Status.Message)
	})

	t.Run("unchanged status is skipped", func(t *testing.T) {
		c, pod := newPodStatusClient(t)

		deferred, err := DeferStatusUpdate(context.Background(), c, pod, logger)
		require.NoError(t, err)

		require.NoError(t, deferred())
	})
}

func TestDeferStatusUpdateMetricsOnUpdateError(t *testing.T) {
	metrics := &recordingStatusMetrics{}
	logger := logrus.NewEntry(logrus.New())

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "default",
		},
	}

	deferred, err := DeferStatusUpdate(context.Background(), failingStatusClient{}, pod, logger, WithStatusUpdateMetrics(metrics))
	require.NoError(t, err)

	pod.Status.Message = "changed"

	assert.Error(t, deferred())
	assert.Equal(t, 0, metrics.performed)
	assert.Equal(t, 0, metrics.skipped)
}

func TestDeferStatusUpdateNilStatus(t *testing.T) {
	metrics := &recordingStatusMetrics{}
	logger := logrus.NewEntry(logrus.New())

	o := &nilStatusObject{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"}}

	deferred, err := DeferStatusUpdate(context.Background(), failingStatusClient{}, o, logger, WithStatusUpdateMetrics(metrics))
	require.NoError(t, err)

	require.NoError(t, deferred())
	assert.Equal(t, 0, metrics.performed)
	assert.Equal(t, 0, metrics.skipped)
}

func TestNopStatusUpdateMetrics(t *testing.T) {
	var m StatusUpdateMetrics = NopStatusUpdateMetrics{}

	assert.NotPanics(t, func() {
		m.StatusUpdateSkipped()
		m.StatusUpdatePerformed()
	})
}
