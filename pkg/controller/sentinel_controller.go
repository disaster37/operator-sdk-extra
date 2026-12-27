package controller

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"emperror.dev/errors"
	"github.com/disaster37/operator-sdk-extra/pkg/apis/shared"
	"github.com/google/go-cmp/cmp"
	"github.com/mitchellh/copystructure"
	"github.com/sirupsen/logrus"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// SentinelReconciler must be used when you look resource that your operator is not the owner like ingress, secret, configMap, etc.
// Some time you should to generate somme resource from labels or annotations ...
// It the use case of this controller
type SentinelReconciler interface {

	// Reconcile permit to orchestrate all phase needed to successfully reconcile the object
	Reconcile(ctx context.Context, req ctrl.Request, o client.Object, data map[string]interface{}, reconciler SentinelReconcilerAction) (res ctrl.Result, err error)
}

// BasicSentinelReconciler is the basic sentinel reconsiler
type BasicSentinelReconciler struct {
	BasicReconciler
}

// NewBasicSentinelReconciler reconciles children without managing a parent finalizer.
func NewBasicSentinelReconciler(client client.Client, name string, logger *logrus.Entry, recorder record.EventRecorder) SentinelReconciler {
	return NewBasicSentinelReconcilerWithFinalizer(client, name, "", nil, logger, recorder)
}

// Keep the selector out of the exported BasicSentinelReconciler struct so
// existing struct literals and the original constructor remain compatible.
type finalizingSentinelReconciler struct {
	*BasicSentinelReconciler
	matches func(client.Object) bool
}

// NewBasicSentinelReconcilerWithFinalizer registers a finalizer on parents
// selected by matches, for example by a template annotation. The selector
// only controls registration. Deletion still runs if the marker is removed.
// An empty finalizer disables the hook. A non-empty finalizer with a nil
// selector panics, to avoid claiming all resources watched by the controller.
func NewBasicSentinelReconcilerWithFinalizer(
	c client.Client, name string, finalizer shared.FinalizerName, matches func(client.Object) bool,
	logger *logrus.Entry, recorder record.EventRecorder,
) SentinelReconciler {
	r := &BasicSentinelReconciler{
		BasicReconciler: NewBasicReconciler(c, recorder, finalizer, logger.WithField("reconciler", name)),
	}
	if finalizer == "" {
		return r
	}
	if matches == nil {
		panic("a sentinel finalizer requires a parent selector")
	}
	return &finalizingSentinelReconciler{BasicSentinelReconciler: r, matches: matches}
}

func (h *finalizingSentinelReconciler) Reconcile(ctx context.Context, req ctrl.Request, o client.Object, data map[string]any, action SentinelReconcilerAction) (ctrl.Result, error) {
	return h.reconcile(ctx, req, o, data, action, h.matches)
}

func (h *BasicSentinelReconciler) Reconcile(ctx context.Context, req ctrl.Request, o client.Object, data map[string]any, action SentinelReconcilerAction) (ctrl.Result, error) {
	return h.reconcile(ctx, req, o, data, action, nil)
}

func (h *BasicSentinelReconciler) reconcile(
	ctx context.Context, req ctrl.Request, o client.Object, data map[string]any,
	reconcilerAction SentinelReconcilerAction, matches func(client.Object) bool,
) (res ctrl.Result, err error) {

	var (
		read SentinelRead
		diff SentinelDiff
	)

	// Init logger
	logger := h.BasicReconciler.logger.WithFields(logrus.Fields{
		"name":      req.Name,
		"namespace": req.Namespace,
	})
	logger.Infof("Starting reconcile loop")
	defer logger.Info("Finish reconcile loop")

	// Wait few second to be sure status is propaged througout ETCD
	time.Sleep(time.Second * 1)

	// Get current resource
	if err = h.Client().Get(ctx, req.NamespacedName, o); err != nil {
		if k8serrors.IsNotFound(err) {
			return res, nil
		}
		logger.Errorf("Error when get object: %s", err.Error())
		return res, errors.Wrap(err, ErrWhenGetObjectFromReconciler.Error())
	}
	logger.Debug("Get object successfully")

	// Keep the fetched version for the final update. Actions can mutate o.
	var deletingParent client.Object
	if matches != nil && !o.GetDeletionTimestamp().IsZero() {
		if !controllerutil.ContainsFinalizer(o, h.finalizer.String()) {
			return res, nil
		}
		deletingParent = o.DeepCopyObject().(client.Object)
	}

	// Removing the last finalizer may delete the parent immediately.
	if deletingParent == nil && getObjectStatus(o) != nil {
		currentStatus, err := copystructure.Copy(getObjectStatus(o))
		if err != nil {
			logger.Errorf("Error when get object status: %s", err.Error())
			return res, errors.Wrap(err, ErrWhenGetObjectStatus.Error())
		}
		defer func() {
			if !reflect.DeepEqual(currentStatus, getObjectStatus(o)) {
				logger.Debugf("Detect that it need to update status with diff:\n%s", cmp.Diff(currentStatus, getObjectStatus(o)))
				if err = h.Client().Status().Update(ctx, o); err != nil {
					logger.Errorf("Error when update resource status: %s", err.Error())
				}
				logger.Debug("Update status successfully")
			}
		}()
	}

	// A paused reconciler must still release an owned finalizer.
	if deletingParent == nil && o.GetAnnotations()[fmt.Sprintf("%s/ignoreReconcile", BaseAnnotation)] == "true" {
		logger.Info("Found annotation on ressource to ignore reconcile")
		return res, nil
	}

	// Persist ownership before creating any children, then read a fresh parent.
	if matches != nil && deletingParent == nil &&
		!controllerutil.ContainsFinalizer(o, h.finalizer.String()) && matches(o) {
		parent := o.DeepCopyObject().(client.Object)
		controllerutil.AddFinalizer(parent, h.finalizer.String())
		if err = h.Client().Update(ctx, parent); err != nil {
			if k8serrors.IsNotFound(err) {
				return res, nil
			}
			return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenAddFinalizer.Error()), logger)
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Configure to optional get driver client (call meta)
	res, err = reconcilerAction.Configure(ctx, req, o, data, logger)
	if err != nil {
		logger.Errorf("Error when call 'configure' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallConfigureFromReconciler.Error()), logger)
	}
	logger.Debug("Call 'configure' from reconciler successfully")
	if res != (ctrl.Result{}) {
		return res, nil
	}

	// Read resources
	read, res, err = reconcilerAction.Read(ctx, o, data, logger)
	if err != nil {
		logger.Errorf("Error when call 'read' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallReadFromReconciler.Error()), logger)
	}
	logger.Debug("Call 'read' from reconciler successfully")
	if res != (ctrl.Result{}) {
		return res, nil
	}

	if deletingParent != nil {
		if read == nil {
			err = errors.Wrap(ErrWhenCallReadFromReconciler, "missing sentinel state during deletion")
			return reconcilerAction.OnError(ctx, o, data, err, logger)
		}
		if err = deleteSentinelChildren(ctx, o, read, data, reconcilerAction, logger); err != nil {
			return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallDeleteFromReconciler.Error()), logger)
		}
		controllerutil.RemoveFinalizer(deletingParent, h.finalizer.String())
		if err = h.Client().Update(ctx, deletingParent); err != nil && !k8serrors.IsNotFound(err) {
			return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenDeleteFinalizer.Error()), logger)
		}
		return ctrl.Result{}, nil
	}

	// Check if diff exist
	diff, res, err = reconcilerAction.Diff(ctx, o, read, data, logger, reconcilerAction.GetIgnoresDiff()...)
	if err != nil {
		logger.Errorf("Failed to call 'diff' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallDiffFromReconciler.Error()), logger)
	}
	logger.Debugf("Call 'diff' from reconciler successfully with diff:\n%s", diff.Diff())
	if res != (ctrl.Result{}) {
		return res, nil
	}

	if diff.NeedCreate() {
		res, err = reconcilerAction.Create(ctx, o, data, diff.GetObjectsToCreate(), logger)
		if err != nil {
			logger.Errorf("Failed to call 'create' from reconciler: %s", err.Error())
			return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallCreateFromReconciler.Error()), logger)
		}
		logger.Debug("Call 'create' from reconciler successfully")
		if res != (ctrl.Result{}) {
			return res, nil
		}
	}

	if diff.NeedUpdate() {
		res, err = reconcilerAction.Update(ctx, o, data, diff.GetObjectsToUpdate(), logger)
		if err != nil {
			logger.Errorf("Failed to call 'update' from reconciler: %s", err.Error())
			return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallUpdateFromReconciler.Error()), logger)
		}
		logger.Debug("Call 'update' from reconciler successfully")
		if res != (ctrl.Result{}) {
			return res, nil
		}
	}

	if diff.NeedDelete() {
		err = reconcilerAction.Delete(ctx, o, data, diff.GetObjectsToDelete(), logger)
		if err != nil {
			logger.Errorf("Failed to call 'delete' from reconciler: %s", err.Error())
			return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallUpdateFromReconciler.Error()), logger)
		}
		logger.Debug("Call 'delete' from reconciler successfully")
		if res != (ctrl.Result{}) {
			return res, nil
		}
	}

	res, err = reconcilerAction.OnSuccess(ctx, o, data, diff, logger)
	if err != nil {
		logger.Errorf("Error when call 'onSuccess' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, ErrWhenCallOnSuccessFromReconciler.Error()), logger)
	}
	logger.Debug("Call 'onSuccess' from reconciler")

	return res, nil
}

func deleteSentinelChildren(
	ctx context.Context, o client.Object, read SentinelRead, data map[string]any,
	action SentinelReconcilerAction, logger *logrus.Entry,
) error {
	// Delete may stop on the first missing object. Isolate each deletion so a
	// stale Read cannot cause the remaining children to be skipped.
	for _, objects := range read.GetAllCurrentObjects() {
		for _, object := range objects {
			err := action.Delete(ctx, o, data, []client.Object{object}, logger)
			if err != nil && !k8serrors.IsNotFound(err) {
				return err
			}
		}
	}

	return nil
}
