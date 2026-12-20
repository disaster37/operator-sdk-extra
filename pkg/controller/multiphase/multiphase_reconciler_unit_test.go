package multiphase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/disaster37/operator-sdk-extra/v3/pkg/apis/shared"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type mockMultiPhaseReconcilerAction struct {
	MultiPhaseReconcilerAction[*MockMultiPhaseObject]
	configureRes reconcile.Result
	configureErr error
	readRes      reconcile.Result
	readErr      error
	deleteErr    error
	onSuccessRes reconcile.Result
	onSuccessErr error
	onErrorRes   reconcile.Result
	onErrorErr   error
}

func (m *mockMultiPhaseReconcilerAction) Configure(ctx context.Context, req reconcile.Request, o *MockMultiPhaseObject, data map[string]any, logger *logrus.Entry) (res reconcile.Result, err error) {
	return m.configureRes, m.configureErr
}

func (m *mockMultiPhaseReconcilerAction) Read(ctx context.Context, o *MockMultiPhaseObject, data map[string]any, logger *logrus.Entry) (res reconcile.Result, err error) {
	return m.readRes, m.readErr
}

func (m *mockMultiPhaseReconcilerAction) Delete(ctx context.Context, o *MockMultiPhaseObject, data map[string]any, logger *logrus.Entry) (err error) {
	return m.deleteErr
}

func (m *mockMultiPhaseReconcilerAction) OnSuccess(ctx context.Context, o *MockMultiPhaseObject, data map[string]any, logger *logrus.Entry) (res reconcile.Result, err error) {
	return m.onSuccessRes, m.onSuccessErr
}

func (m *mockMultiPhaseReconcilerAction) OnError(ctx context.Context, o *MockMultiPhaseObject, data map[string]any, currentErr error, logger *logrus.Entry) (res reconcile.Result, err error) {
	return m.onErrorRes, m.onErrorErr
}

func TestMultiPhaseReconcilerNew(t *testing.T) {
	scheme := runtime.NewScheme()
	err := clientgoscheme.AddToScheme(scheme)
	require.NoError(t, err)

	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	logger := logrus.NewEntry(logrus.StandardLogger())
	recorder := record.NewFakeRecorder(10)

	reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test-reconciler", "finalizer", logger, recorder)
	assert.NotNil(t, reconciler)
}

func TestDefaultMultiPhaseReconciler_Reconcile(t *testing.T) {
	scheme := runtime.NewScheme()
	err := clientgoscheme.AddToScheme(scheme)
	require.NoError(t, err)

	gvk := schema.GroupVersionKind{Group: "test", Version: "v1", Kind: "MockMultiPhaseObject"}
	scheme.AddKnownTypeWithName(gvk, &MockMultiPhaseObject{})

	obj := &MockMultiPhaseObject{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: MockMultiPhaseObjectStatus{},
	}

	t.Run("get object returns not found - returns empty result", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)
		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "nonexistent", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{}

		res, err := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, mockAction)
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)
	})

	t.Run("configure error calls onError", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)

		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{
			configureErr: errors.New("configure failed"),
			onErrorRes:   reconcile.Result{RequeueAfter: time.Millisecond},
		}

		res, _ := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, mockAction)
		assert.Greater(t, res.RequeueAfter, time.Duration(0))
	})

	t.Run("configure returns requeue - short circuits", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)

		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{
			configureRes: reconcile.Result{RequeueAfter: time.Millisecond},
		}

		res, err := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, mockAction)
		assert.NoError(t, err)
		assert.Greater(t, res.RequeueAfter, time.Duration(0))
	})

	t.Run("read error calls onError", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)

		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{
			readErr:    errors.New("read failed"),
			onErrorRes: reconcile.Result{RequeueAfter: time.Millisecond},
		}

		res, _ := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, mockAction)
		assert.Greater(t, res.RequeueAfter, time.Duration(0))
	})

	t.Run("add finalizer on object without finalizer", func(t *testing.T) {
		objNoFinalizer := &MockMultiPhaseObject{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-finalizer",
				Namespace: "default",
				UID:       types.UID("test-uid"),
			},
			Status: MockMultiPhaseObjectStatus{},
		}
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objNoFinalizer).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)

		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "test-finalizer", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-finalizer", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{}

		res, err := reconciler.Reconcile(context.Background(), req, objNoFinalizer, map[string]any{}, mockAction)
		assert.NoError(t, err)
		assert.Greater(t, res.RequeueAfter, time.Duration(0))
	})

	t.Run("ignore reconcile with annotation", func(t *testing.T) {
		objWithAnnotation := &MockMultiPhaseObject{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-anno",
				Namespace: "default",
				UID:       types.UID("test-uid"),
				Annotations: map[string]string{
					"operator-sdk-extra.webcenter.fr/ignoreReconcile": "true",
				},
			},
			Status: MockMultiPhaseObjectStatus{},
		}
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objWithAnnotation).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)

		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-anno", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{}

		res, err := reconciler.Reconcile(context.Background(), req, objWithAnnotation, map[string]any{}, mockAction)
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)
	})

	t.Run("deleting object with finalizer - removes finalizer", func(t *testing.T) {
		now := metav1.Now()
		obj := &MockMultiPhaseObject{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "test-delete",
				Namespace:         "default",
				UID:               types.UID("test-uid"),
				DeletionTimestamp: &now,
				Finalizers:        []string{"test-finalizer"},
			},
			Status: MockMultiPhaseObjectStatus{},
		}
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()
		logger := logrus.NewEntry(logrus.StandardLogger())
		recorder := record.NewFakeRecorder(10)

		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "test-finalizer", logger, recorder)

		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-delete", Namespace: "default"}}
		mockAction := &mockMultiPhaseReconcilerAction{}

		res, err := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, mockAction)
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)
	})
}

// mockObjectStepReconcilerAction is a happy-path step action mock typed over *MockMultiPhaseObject.
type mockObjectStepReconcilerAction struct {
	MultiPhaseStepReconcilerAction[*MockMultiPhaseObject, client.Object]
	phaseName shared.PhaseName
	readCalls int
}

func (m *mockObjectStepReconcilerAction) GetPhaseName() shared.PhaseName {
	return m.phaseName
}

func (m *mockObjectStepReconcilerAction) Configure(ctx context.Context, req reconcile.Request, o *MockMultiPhaseObject, logger *logrus.Entry) (reconcile.Result, error) {
	return reconcile.Result{}, nil
}

func (m *mockObjectStepReconcilerAction) Read(ctx context.Context, o *MockMultiPhaseObject, data map[string]any, logger *logrus.Entry) (MultiPhaseRead[client.Object], reconcile.Result, error) {
	m.readCalls++
	return NewMultiPhaseRead[client.Object](), reconcile.Result{}, nil
}

func (m *mockObjectStepReconcilerAction) Diff(ctx context.Context, o *MockMultiPhaseObject, read MultiPhaseRead[client.Object], data map[string]any, logger *logrus.Entry) (MultiPhaseDiff[client.Object], reconcile.Result, error) {
	return NewMultiPhaseDiff[client.Object](), reconcile.Result{}, nil
}

func (m *mockObjectStepReconcilerAction) OnSuccess(ctx context.Context, o *MockMultiPhaseObject, data map[string]any, diff MultiPhaseDiff[client.Object], logger *logrus.Entry) (reconcile.Result, error) {
	return reconcile.Result{}, nil
}

func TestNewMultiPhaseReconcilerDefaults(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	logger := logrus.NewEntry(logrus.New())
	recorder := record.NewFakeRecorder(10)

	reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test-reconciler", "finalizer", logger, recorder)

	defaultReconciler, ok := reconciler.(*DefaultMultiPhaseReconciler[*MockMultiPhaseObject])
	require.True(t, ok)

	// Both delays are disabled by default.
	assert.Equal(t, time.Duration(0), DefaultReconcileDelay)
	assert.Equal(t, time.Duration(0), DefaultStepDelay)
	assert.Equal(t, DefaultReconcileDelay, defaultReconciler.reconcileDelay)
	assert.Equal(t, DefaultStepDelay, defaultReconciler.stepDelay)
}

func TestWithReconcileDelayAndStepDelay(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	logger := logrus.NewEntry(logrus.New())
	recorder := record.NewFakeRecorder(10)

	t.Run("explicit values are applied", func(t *testing.T) {
		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](
			c, "test-reconciler", "finalizer", logger, recorder,
			WithReconcileDelay(2*time.Second), WithStepDelay(25*time.Millisecond),
		)

		defaultReconciler, ok := reconciler.(*DefaultMultiPhaseReconciler[*MockMultiPhaseObject])
		require.True(t, ok)

		assert.Equal(t, 2*time.Second, defaultReconciler.reconcileDelay)
		assert.Equal(t, 25*time.Millisecond, defaultReconciler.stepDelay)
	})

	t.Run("zero values disable the sleeps", func(t *testing.T) {
		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](
			c, "test-reconciler", "finalizer", logger, recorder,
			WithReconcileDelay(0), WithStepDelay(0),
		)

		defaultReconciler, ok := reconciler.(*DefaultMultiPhaseReconciler[*MockMultiPhaseObject])
		require.True(t, ok)

		assert.Equal(t, time.Duration(0), defaultReconciler.reconcileDelay)
		assert.Equal(t, time.Duration(0), defaultReconciler.stepDelay)
	})

	t.Run("negative values are clamped to zero", func(t *testing.T) {
		reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](
			c, "test-reconciler", "finalizer", logger, recorder,
			WithReconcileDelay(-time.Second), WithStepDelay(-time.Millisecond),
		)

		defaultReconciler, ok := reconciler.(*DefaultMultiPhaseReconciler[*MockMultiPhaseObject])
		require.True(t, ok)

		assert.Equal(t, time.Duration(0), defaultReconciler.reconcileDelay)
		assert.Equal(t, time.Duration(0), defaultReconciler.stepDelay)
	})
}

// newDelayTestFixture builds a reconciler over a fake client holding the object,
// with one step action, ready for a happy-path reconcile.
func newDelayTestFixture(t *testing.T, opts ...MultiPhaseReconcilerOption) (MultiPhaseReconciler[*MockMultiPhaseObject], *MockMultiPhaseObject, reconcile.Request, *mockObjectStepReconcilerAction) {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	gvk := schema.GroupVersionKind{Group: "test", Version: "v1", Kind: "MockMultiPhaseObject"}
	scheme.AddKnownTypeWithName(gvk, &MockMultiPhaseObject{})

	obj := &MockMultiPhaseObject{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: MockMultiPhaseObjectStatus{},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()
	logger := logrus.NewEntry(logrus.New())
	recorder := record.NewFakeRecorder(10)

	reconciler := NewMultiPhaseReconciler[*MockMultiPhaseObject](c, "test", "", logger, recorder, opts...)
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test", Namespace: "default"}}

	return reconciler, obj, req, &mockObjectStepReconcilerAction{phaseName: "test-phase"}
}

func TestReconcileWithZeroDelaysIsFast(t *testing.T) {
	reconciler, obj, req, stepAction := newDelayTestFixture(t, WithReconcileDelay(0), WithStepDelay(0))

	start := time.Now()
	res, err := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, &mockMultiPhaseReconcilerAction{}, stepAction)
	elapsed := time.Since(start)

	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, res)
	assert.Equal(t, 1, stepAction.readCalls)
	// The historical defaults would have slept at least one second here.
	assert.Less(t, elapsed, 500*time.Millisecond)
}

func TestReconcileWithCustomDelays(t *testing.T) {
	reconciler, obj, req, stepAction := newDelayTestFixture(t,
		WithReconcileDelay(50*time.Millisecond),
		WithStepDelay(20*time.Millisecond),
	)

	start := time.Now()
	res, err := reconciler.Reconcile(context.Background(), req, obj, map[string]any{}, &mockMultiPhaseReconcilerAction{}, stepAction)
	elapsed := time.Since(start)

	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, res)
	assert.Equal(t, 1, stepAction.readCalls)
	// time.Sleep never returns early, so both sleeps are honored.
	assert.GreaterOrEqual(t, elapsed, 70*time.Millisecond)
}
