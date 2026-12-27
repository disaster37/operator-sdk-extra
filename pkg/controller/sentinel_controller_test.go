package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	sentinelMarker    = "example.org/template"
	sentinelFinalizer = "example.org/cleanup"
	otherFinalizer    = "example.org/other"
)

type sentinelTestAction struct {
	SentinelReconcilerAction
	read       SentinelRead
	readResult ctrl.Result
	readErr    error
	reads      int
	successes  int
}

func (a *sentinelTestAction) Read(context.Context, client.Object, map[string]any, *logrus.Entry) (SentinelRead, ctrl.Result, error) {
	a.reads++
	return a.read, a.readResult, a.readErr
}

func (a *sentinelTestAction) OnSuccess(context.Context, client.Object, map[string]any, SentinelDiff, *logrus.Entry) (ctrl.Result, error) {
	a.successes++
	return ctrl.Result{}, nil
}

func sentinelParent() *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: "parent", Namespace: "default",
		Annotations: map[string]string{sentinelMarker: "active"},
		Finalizers:  []string{otherFinalizer},
	}}
}

func sentinelFixture(c client.Client) (SentinelReconciler, *sentinelTestAction) {
	recorder := record.NewFakeRecorder(20)
	match := func(o client.Object) bool { return o.GetAnnotations()[sentinelMarker] != "" }
	r := NewBasicSentinelReconcilerWithFinalizer(c, "test", sentinelFinalizer, match, logrus.NewEntry(logrus.New()), recorder)
	return r, &sentinelTestAction{SentinelReconcilerAction: NewBasicSentinelAction(c, recorder), read: NewBasicSentinelRead()}
}

func reconcileSentinel(r SentinelReconciler, action SentinelReconcilerAction) (ctrl.Result, error) {
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(sentinelParent())}
	return r.Reconcile(context.Background(), req, &corev1.ConfigMap{}, nil, action)
}

func TestSentinelRegistration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := sentinelParent()
	c := fake.NewClientBuilder().WithObjects(p).Build()
	r, action := sentinelFixture(c)

	result, err := reconcileSentinel(r, action)
	require.NoError(t, err)
	require.True(t, result.Requeue)
	require.Zero(t, action.reads)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	require.ElementsMatch(t, []string{otherFinalizer, sentinelFinalizer}, p.Finalizers)
	version := p.ResourceVersion

	result, err = reconcileSentinel(r, action)
	require.NoError(t, err)
	require.Zero(t, result)
	require.Equal(t, 1, action.successes)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	require.Equal(t, version, p.ResourceVersion)
}

func TestSentinelSelection(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		marker, ignored, deleting, legacy bool
		wantSuccess                       int
	}{
		{name: "no marker", wantSuccess: 1},
		{name: "ignored", marker: true, ignored: true},
		{name: "deleting without our finalizer", marker: true, deleting: true},
		{name: "legacy normal", marker: true, legacy: true, wantSuccess: 1},
		{name: "legacy deleting", marker: true, deleting: true, legacy: true, wantSuccess: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := sentinelParent()
			if !tc.marker {
				delete(p.Annotations, sentinelMarker)
			}
			if tc.ignored {
				p.Annotations[BaseAnnotation+"/ignoreReconcile"] = "true"
			}
			if tc.deleting {
				now := metav1.Now()
				p.DeletionTimestamp = &now
			}
			c := fake.NewClientBuilder().WithObjects(p).Build()
			r, action := sentinelFixture(c)
			if tc.legacy {
				r = NewBasicSentinelReconciler(c, "legacy", logrus.NewEntry(logrus.New()), action.Recorder())
			}
			result, err := reconcileSentinel(r, action)
			require.NoError(t, err)
			require.Zero(t, result)
			require.Equal(t, tc.wantSuccess, action.reads)
			require.Equal(t, tc.wantSuccess, action.successes)
			require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(p), p))
			require.Equal(t, []string{otherFinalizer}, p.Finalizers)
		})
	}
}

func TestSentinelCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := sentinelParent()
	p.Finalizers = append(p.Finalizers, sentinelFinalizer)
	p.Annotations = map[string]string{BaseAnnotation + "/ignoreReconcile": "true"}
	first := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "first", Namespace: p.Namespace}}
	second := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: p.Namespace}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: p.Namespace}}
	expected := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "expected", Namespace: p.Namespace}}
	transient := errors.New("temporary delete failure")
	fail := true
	c := fake.NewClientBuilder().WithObjects(p, first, second, secret, expected).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			if o.GetName() == second.Name && fail {
				fail = false
				return transient
			}
			return c.Delete(ctx, o, opts...)
		},
	}).Build()
	r, action := sentinelFixture(c)
	action.read.SetCurrentObjects("configmaps", []client.Object{first, second})
	action.read.SetCurrentObjects("secrets", []client.Object{secret})
	action.read.SetExpectedObjects("configmaps", []client.Object{expected})
	require.NoError(t, c.Delete(ctx, p))

	_, err := reconcileSentinel(r, action)
	require.ErrorIs(t, err, transient)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	require.Contains(t, p.Finalizers, sentinelFinalizer)
	require.True(t, apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(first), first)))
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(second), second))

	// On retry the same Read still lists the missing first child.
	_, err = reconcileSentinel(r, action)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	require.Equal(t, []string{otherFinalizer}, p.Finalizers)
	require.True(t, apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(second), second)))
	require.True(t, apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(secret), secret)))
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(expected), expected))
	require.Zero(t, action.successes)
}

func TestSentinelWaitsForRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := sentinelParent()
	p.Finalizers = []string{sentinelFinalizer}
	c := fake.NewClientBuilder().WithObjects(p).Build()
	r, action := sentinelFixture(c)
	require.NoError(t, c.Delete(ctx, p))

	action.readErr = errors.New("temporary read failure")
	_, err := reconcileSentinel(r, action)
	require.ErrorIs(t, err, action.readErr)
	action.readErr = nil
	action.readResult = ctrl.Result{RequeueAfter: time.Minute}
	result, err := reconcileSentinel(r, action)
	require.NoError(t, err)
	require.Equal(t, action.readResult, result)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	require.Contains(t, p.Finalizers, sentinelFinalizer)

	action.readResult = ctrl.Result{}
	_, err = reconcileSentinel(r, action)
	require.NoError(t, err)
	require.True(t, apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(p), p)))
	_, err = reconcileSentinel(r, action)
	require.NoError(t, err)
	require.Equal(t, 3, action.reads)
}

func TestSentinelFinalizerRequiresSelector(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	require.Panics(t, func() {
		NewBasicSentinelReconcilerWithFinalizer(c, "test", sentinelFinalizer, nil, logrus.NewEntry(logrus.New()), record.NewFakeRecorder(1))
	})
}

func TestSentinelFinalizerUpdateErrors(t *testing.T) {
	for _, tc := range []struct {
		name               string
		deleting, notFound bool
	}{
		{name: "add conflict"},
		{name: "gone before add", notFound: true},
		{name: "remove conflict", deleting: true},
		{name: "gone before removal", deleting: true, notFound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := sentinelParent()
			if tc.deleting {
				now := metav1.Now()
				p.DeletionTimestamp = &now
				p.Finalizers = append(p.Finalizers, sentinelFinalizer)
			}
			resource := corev1.Resource("configmaps")
			updates := 0
			c := fake.NewClientBuilder().WithObjects(p).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
					updates++
					if tc.notFound {
						return apierrors.NewNotFound(resource, p.Name)
					}
					return apierrors.NewConflict(resource, p.Name, errors.New("stale version"))
				},
			}).Build()
			r, action := sentinelFixture(c)
			result, err := reconcileSentinel(r, action)
			require.Equal(t, 1, updates)
			require.Zero(t, result)
			if tc.notFound {
				require.NoError(t, err)
			} else {
				require.True(t, apierrors.IsConflict(err))
			}
			current := &corev1.ConfigMap{}
			require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(p), current))
			require.Equal(t, p.Finalizers, current.Finalizers)
		})
	}
}

func TestSentinelMissingReadDoesNotReleaseFinalizer(t *testing.T) {
	t.Parallel()
	p := sentinelParent()
	p.Finalizers = []string{sentinelFinalizer}
	c := fake.NewClientBuilder().WithObjects(p).Build()
	r, action := sentinelFixture(c)
	action.read = nil
	ctx := context.Background()
	require.NoError(t, c.Delete(ctx, p))
	_, err := reconcileSentinel(r, action)
	require.ErrorIs(t, err, ErrWhenCallReadFromReconciler)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	require.Contains(t, p.Finalizers, sentinelFinalizer)
}
