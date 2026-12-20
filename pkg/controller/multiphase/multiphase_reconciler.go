package multiphase

import (
	"context"
	"time"

	"emperror.dev/errors"
	"github.com/disaster37/operator-sdk-extra/v3/pkg/apis/shared"
	"github.com/disaster37/operator-sdk-extra/v3/pkg/controller"
	"github.com/disaster37/operator-sdk-extra/v3/pkg/object"
	"github.com/sirupsen/logrus"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// MultiPhaseReconciler the reconciler to implement whe you need to create multiple resources on k8s
type MultiPhaseReconciler[k8sObject object.MultiPhaseObject] interface {
	controller.Reconciler

	// Reconcile permit to orchestrate all phase needed to successfully reconcile the object
	Reconcile(ctx context.Context, req reconcile.Request, o k8sObject, data map[string]interface{}, reconcilerAction MultiPhaseReconcilerAction[k8sObject], reconcilersStepAction ...MultiPhaseStepReconcilerAction[k8sObject, client.Object]) (res reconcile.Result, err error)
}

const (
	// DefaultReconcileDelay is the default delay slept at the start of every Reconcile.
	// It is disabled (0) by default: operators that need the historical delay to let
	// the status propagate throughout etcd must opt in explicitly with
	// WithReconcileDelay(1 * time.Second).
	DefaultReconcileDelay = 0 * time.Second

	// DefaultStepDelay is the default delay slept between two step reconciler
	// executions. It is disabled (0) by default: operators that need the historical
	// delay must opt in explicitly with WithStepDelay(1 * time.Millisecond).
	DefaultStepDelay = 0 * time.Millisecond
)

// MultiPhaseReconcilerOption configures optional behavior of DefaultMultiPhaseReconciler.
// It is not generic, so WithReconcileDelay / WithStepDelay can be used without
// repeating the reconciled object type at every call site.
type MultiPhaseReconcilerOption func(*multiPhaseReconcilerConfig)

type multiPhaseReconcilerConfig struct {
	reconcileDelay time.Duration
	stepDelay      time.Duration
}

// WithReconcileDelay sets the delay slept at the start of every Reconcile call.
// The sleep is disabled by default; set it to 1 * time.Second to reproduce the
// historical behavior. Negative values are clamped to 0.
func WithReconcileDelay(d time.Duration) MultiPhaseReconcilerOption {
	return func(cfg *multiPhaseReconcilerConfig) {
		if d < 0 {
			d = 0
		}
		cfg.reconcileDelay = d
	}
}

// WithStepDelay sets the delay slept between each step reconciler execution.
// The sleep is disabled by default; set it to 1 * time.Millisecond to reproduce
// the historical behavior. Negative values are clamped to 0.
func WithStepDelay(d time.Duration) MultiPhaseReconcilerOption {
	return func(cfg *multiPhaseReconcilerConfig) {
		if d < 0 {
			d = 0
		}
		cfg.stepDelay = d
	}
}

// DefaultMultiPhaseReconciler is the default multi phase reconsiler you can used when  you should to create multiple k8s resources
type DefaultMultiPhaseReconciler[k8sObject object.MultiPhaseObject] struct {
	controller.Reconciler
	reconcilerStep MultiPhaseStepReconciler[k8sObject, client.Object]
	reconcileDelay time.Duration
	stepDelay      time.Duration
}

// NewMultiPhaseReconciler is the default implementation of MultiPhaseReconciler
func NewMultiPhaseReconciler[k8sObject object.MultiPhaseObject](c client.Client, name string, finalizer shared.FinalizerName, logger *logrus.Entry, recorder record.EventRecorder, opts ...MultiPhaseReconcilerOption) (multiPhaseReconciler MultiPhaseReconciler[k8sObject]) {
	cfg := multiPhaseReconcilerConfig{
		reconcileDelay: DefaultReconcileDelay,
		stepDelay:      DefaultStepDelay,
	}
	for _, opt := range opts {
		opt(&cfg)
	}

	return &DefaultMultiPhaseReconciler[k8sObject]{
		Reconciler: controller.NewReconciler(
			c,
			recorder,
			finalizer,
			logger.WithFields(logrus.Fields{
				"reconciler": name,
			}),
		),
		reconcilerStep: NewMultiPhaseStepReconciler[k8sObject, client.Object](c, logger, recorder),
		reconcileDelay: cfg.reconcileDelay,
		stepDelay:      cfg.stepDelay,
	}
}

func (h *DefaultMultiPhaseReconciler[k8sObject]) Reconcile(ctx context.Context, req reconcile.Request, o k8sObject, data map[string]interface{}, reconcilerAction MultiPhaseReconcilerAction[k8sObject], reconcilersStepAction ...MultiPhaseStepReconcilerAction[k8sObject, client.Object]) (res reconcile.Result, err error) {
	// Init logger
	logger := h.Logger().WithFields(logrus.Fields{
		"name":      req.Name,
		"namespace": req.Namespace,
	})
	logger.Infof("Starting reconcile loop")
	defer logger.Info("Finish reconcile loop")

	// Wait to be sure the status is propagated throughout ETCD (configurable, disabled by default)
	if h.reconcileDelay > 0 {
		logger.Debugf("Wait %s to be sure status is propagated throughout ETCD", h.reconcileDelay)
		time.Sleep(h.reconcileDelay)
	}

	// Get current resource
	found, err := controller.GetObjectFromReconciler(ctx, h.Client(), req, o, logger)
	if err != nil {
		return res, err
	}
	if !found {
		return res, nil
	}

	// Add finalizer
	if h.Finalizer().String() != "" {
		if !controllerutil.ContainsFinalizer(o, h.Finalizer().String()) {
			controllerutil.AddFinalizer(o, h.Finalizer().String())
			if err = h.Client().Update(ctx, o); err != nil {
				logger.Errorf("Error when add finalizer: %s", err.Error())
				return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenAddFinalizer.Error()), logger)
			}
			logger.Debug("Add finalizer successfully, force requeue object")
			return reconcile.Result{RequeueAfter: time.Millisecond}, nil
		}
	}

	// Handle status update if exist
	deferStatusUpdate, err := controller.DeferStatusUpdate(ctx, h.Client(), o, logger)
	if err != nil {
		return res, err
	}
	defer func() {
		if statusErr := deferStatusUpdate(); statusErr != nil {
			err = statusErr
		}
	}()

	// Ignore if needed by annotation
	if controller.IsReconcileIgnored(o) {
		logger.Info("Found annotation on ressource to ignore reconcile")
		return res, nil
	}

	// Configure to optional get driver client (call meta)
	res, err = reconcilerAction.Configure(ctx, req, o, data, logger)
	if err != nil {
		logger.Errorf("Error when call 'configure' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenCallConfigureFromReconciler.Error()), logger)
	}
	logger.Debug("Call 'configure' from reconciler successfully")
	if res != (reconcile.Result{}) {
		return res, nil
	}

	// Read resources
	res, err = reconcilerAction.Read(ctx, o, data, logger)
	if err != nil {
		logger.Errorf("Error when call 'read' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenCallReadFromReconciler.Error()), logger)
	}
	logger.Debug("Call 'read' from reconciler successfully")
	if res != (reconcile.Result{}) {
		return res, nil
	}

	// Handle delete finalizer
	if !controller.GetObjectMeta(o).DeletionTimestamp.IsZero() {
		if h.Finalizer().String() != "" && controllerutil.ContainsFinalizer(o, h.Finalizer().String()) {
			if err = reconcilerAction.Delete(ctx, o, data, logger); err != nil {
				logger.Errorf("Error when call 'delete' from reconciler: %s", err.Error())
				return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenCallDeleteFromReconciler.Error()), logger)
			}
			logger.Debug("Delete successfully")

			controllerutil.RemoveFinalizer(o, h.Finalizer().String())
			if err = h.Client().Update(ctx, o); err != nil {
				logger.Errorf("Failed to remove finalizer: %s", err.Error())
				return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenDeleteFinalizer.Error()), logger)
			}
			logger.Debug("Remove finalizer successfully")
		}
		return reconcile.Result{}, nil
	}

	// Call step resonsilers
	for _, reconciler := range reconcilersStepAction {
		logger.Infof("Run phase %s", reconciler.GetPhaseName().String())

		res, err = h.reconcilerStep.Reconcile(ctx, req, o, data, reconciler, logger)
		if err != nil {
			logger.Errorf("Error when call 'reconcile' from step reconciler %s", reconciler.GetPhaseName().String())
			return reconciler.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenCallStepReconcilerFromReconciler.Error()), logger)
		}
		logger.Debug("Call 'reconcile' from step reconciler successfully")
		if res != (reconcile.Result{}) {
			return res, nil
		}

		if h.stepDelay > 0 {
			time.Sleep(h.stepDelay)
		}
	}

	res, err = reconcilerAction.OnSuccess(ctx, o, data, logger)
	if err != nil {
		logger.Errorf("Error when call 'onSuccess' from reconciler: %s", err.Error())
		return reconcilerAction.OnError(ctx, o, data, errors.Wrap(err, controller.ErrWhenCallOnSuccessFromReconciler.Error()), logger)
	}
	logger.Debug("Call 'onSuccess' from reconciler")

	return res, nil
}
