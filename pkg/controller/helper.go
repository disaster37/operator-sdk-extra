package controller

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"emperror.dev/errors"
	"github.com/disaster37/k8s-objectmatcher/patch"
	"github.com/disaster37/operator-sdk-extra/v3/pkg/apis/shared"
	"github.com/google/go-cmp/cmp"
	"github.com/mitchellh/copystructure"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
	v1 "k8s.io/api/core/v1"
	networkv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	RunningPhase   shared.PhaseName     = "running"
	StartingPhase  shared.PhaseName     = "starting"
	ReadyCondition shared.ConditionName = "Ready"
	BaseAnnotation string               = "operator-sdk-extra.webcenter.fr"

	// ShortenError is the historical max length used for truncating error messages.
	// Deprecated: use MaxConditionMessage, MaxEventMessage or MaxStatusMessage instead,
	// combined with UserFacingError to extract the root cause before truncating.
	ShortenError int = 5000

	// MaxConditionMessage is the recommended max length for a metav1.Condition.Message
	// stored in a CRD status. The Kubernetes spec allows up to 32 KiB, but most
	// controllers cap well below 1 KiB to keep `kubectl get` / `kubectl describe` readable.
	MaxConditionMessage = 1024

	// MaxEventMessage is the recommended max length for a corev1.Event message.
	// The Kubernetes event recorder silently drops events whose total size exceeds
	// the etcd object limit (~1.5 MiB), and messages above ~1 KiB are rarely useful
	// when surfaced via `kubectl describe`.
	MaxEventMessage = 512

	// MaxStatusMessage is the recommended max length for the LastErrorMessage
	// field stored in CRD status. Stored in etcd, so kept short to avoid document
	// bloat across repeated failing reconcile loops.
	MaxStatusMessage = 1024

	// DefaultRateLimiterBaseDelay is the default base delay of the per-item
	// exponential backoff used by DefaultControllerRateLimiter.
	DefaultRateLimiterBaseDelay = 1 * time.Second

	// DefaultRateLimiterMaxDelay is the default max delay of the per-item
	// exponential backoff used by DefaultControllerRateLimiter.
	DefaultRateLimiterMaxDelay = 1000 * time.Second

	// DefaultRateLimiterQPS is the default overall token-bucket rate
	// (queries per second) used by DefaultControllerRateLimiter.
	DefaultRateLimiterQPS = 10.0

	// DefaultRateLimiterBurst is the default overall token-bucket burst used by
	// DefaultControllerRateLimiter.
	DefaultRateLimiterBurst = 100
)

// UserFacingError returns a short, human-useful error message from an error chain.
//
// It extracts the deepest (root) cause through errors.Cause — the one produced by
// the underlying library or API — discarding the intermediate wrapping messages
// added by errors.Wrap / errors.Wrapf up the call stack. Those wrapping messages
// remain available via the logger.
//
// The result is truncated to maxLen bytes. When truncation occurs the string is
// suffixed with "..." so the user can see the message was not complete.
//
// If the chain has no extractable cause, the top-level error message is used as-is.
func UserFacingError(err error, maxLen int) string {
	if err == nil {
		return ""
	}

	msg := err.Error()
	if cause := errors.Cause(err); cause != nil && cause != err {
		msg = cause.Error()
	}

	if len(msg) <= maxLen {
		return msg
	}
	if maxLen < 3 {
		return msg[:maxLen]
	}
	return msg[:maxLen-3] + "..."
}

// mustGetField returns the named field of a pointer to a struct client.Object.
// It panics if the object is not a pointer or does not have the field.
func mustGetField(r client.Object, name string) reflect.Value {
	if reflect.TypeOf(r).Kind() != reflect.Pointer {
		panic("Resource must be pointer")
	}
	f := reflect.ValueOf(r).Elem().FieldByName(name)
	if !f.IsValid() {
		panic("Resouce must have field " + name)
	}
	return f
}

// GetObjectMeta permit to get the metata from client.Object
func GetObjectMeta(r client.Object) metav1.ObjectMeta {
	return mustGetField(r, "ObjectMeta").Interface().(metav1.ObjectMeta) //nolint:forcetypeassert // field existence validated above
}

// GetObjectStatus permit to get the status from client.Object
func GetObjectStatus(r client.Object) any {
	return mustGetField(r, "Status").Interface()
}

// MustInjectTypeMeta permit to inject the typeMeta from src to dst
func MustInjectTypeMeta(src, dst client.Object) {
	mustGetField(dst, "TypeMeta").Set(mustGetField(src, "TypeMeta"))
}

// NewControllerRateLimiter returns a rate limiter combining a per-item exponential
// backoff (baseDelay doubling per failure, capped at maxDelay) with an overall
// token bucket (qps, burst), so it never bursts the kube-apiserver.
//
// Use DefaultControllerRateLimiter for the historical defaults.
//
// No validation is performed, matching the thin composition of the underlying
// client-go limiters: baseDelay <= 0 disables the backoff growth, maxDelay caps it,
// and qps <= 0 means the token bucket never refills (only burst is allowed).
func NewControllerRateLimiter[T comparable](baseDelay, maxDelay time.Duration, qps float64, burst int) workqueue.TypedRateLimiter[T] {
	return workqueue.NewTypedMaxOfRateLimiter(
		workqueue.NewTypedItemExponentialFailureRateLimiter[T](baseDelay, maxDelay),
		&workqueue.TypedBucketRateLimiter[T]{Limiter: rate.NewLimiter(rate.Limit(qps), burst)},
	)
}

// DefaultControllerRateLimiter set rate limiter that is lower agressive than the default
func DefaultControllerRateLimiter[T comparable]() workqueue.TypedRateLimiter[T] {
	return NewControllerRateLimiter[T](DefaultRateLimiterBaseDelay, DefaultRateLimiterMaxDelay, DefaultRateLimiterQPS, DefaultRateLimiterBurst)
}

// EnsureNetworkPolicyForWebhook permit to create / update NetworkPolicy for webhook.
//
// SECURITY NOTE: the generated NetworkPolicy has an Ingress rule with an empty
// `From` ([]) which means "allow ingress from ALL sources" to TCP 9443. This is
// intentional: the Kubernetes API server (kube-apiserver) must be able to reach the
// admission/conversion webhook, and the apiserver source is not a stable IP or label
// across providers (EKS/GKE/self-managed control planes differ). The exposure is
// limited to the webhook port (TCP 9443) on the selected pods.
//
// For hardened clusters, restrict this by editing the returned policy to set
// `From` to the control-plane CIDR or a namespace/pod selector matching the
// API server. This helper does not do that automatically because a wrong guess
// silently breaks webhook calls (and therefore all resource admission).
func EnsureNetworkPolicyForWebhook(ctx context.Context, c client.Client, logger *logrus.Entry, namespace string, labels map[string]string, podSelecetors map[string]string) error {
	networkPolicy := &networkv1.NetworkPolicy{}
	expectedNetworkPolicy := &networkv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      "allow-webhook-access-from-any",
			Labels:    labels,
		},
		Spec: networkv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: podSelecetors,
			},
			Ingress: []networkv1.NetworkPolicyIngressRule{
				{
					From: []networkv1.NetworkPolicyPeer{},
					Ports: []networkv1.NetworkPolicyPort{
						{
							Protocol: ptr.To(v1.ProtocolTCP),
							Port:     ptr.To(intstr.FromInt(9443)),
						},
					},
				},
			},
		},
	}

	if err := c.Get(ctx, types.NamespacedName{Namespace: expectedNetworkPolicy.GetNamespace(), Name: expectedNetworkPolicy.GetName()}, networkPolicy); err != nil {
		// Create
		if k8serrors.IsNotFound(err) {
			// Set diff 3-way annotations
			if err := patch.DefaultAnnotator.SetLastAppliedAnnotation(expectedNetworkPolicy); err != nil {
				return errors.Wrap(err, "Error when set annotation for 3-way diff on NetworkPolicy for webhook")
			}
			if err = c.Create(ctx, expectedNetworkPolicy); err != nil {
				return errors.Wrap(err, "Error when create NetworkPolicy for webhook")
			}

			logger.Info("Successfully create networkPolicy for webhook")
			return nil
		}
		return errors.Wrap(err, "Error when get NetworkPolicy for webhook")
	}

	// Diff
	MustInjectTypeMeta(networkPolicy, expectedNetworkPolicy)
	patchResult, err := patch.DefaultPatchMaker.Calculate(networkPolicy, expectedNetworkPolicy)
	if err != nil {
		return errors.Wrap(err, "Error when diffing NetworkPolicy for webhook")
	}

	// Update
	if !patchResult.IsEmpty() {
		patchedNP, ok := patchResult.Patched.(*networkv1.NetworkPolicy)
		if !ok {
			return errors.New("unexpected type in patch result: expected *networkv1.NetworkPolicy")
		}
		if err = c.Update(ctx, patchedNP); err != nil {
			return errors.Wrap(err, "Error when update NetworkPolicy for webhook")
		}
		logger.Info("Successfully update networkPolicy for webhook")
	}

	return nil
}

// GetObjectFromReconciler fetches the reconciled object into o.
// It returns (found=false, nil) when the object no longer exists, so the caller
// can stop the reconcile loop cleanly.
func GetObjectFromReconciler(ctx context.Context, c client.Client, req reconcile.Request, o client.Object, logger *logrus.Entry) (found bool, err error) {
	if err = c.Get(ctx, req.NamespacedName, o); err != nil {
		if k8serrors.IsNotFound(err) {
			return false, nil
		}
		logger.Errorf("Error when get object: %s", err.Error())
		return false, errors.Wrap(err, ErrWhenGetObjectFromReconciler.Error())
	}
	logger.Debug("Get object successfully")
	return true, nil
}

// StatusUpdateMetrics is the observability hook for DeferStatusUpdate.
type StatusUpdateMetrics interface {
	// StatusUpdateSkipped is called when the deferred check detects no status change
	// (no API write performed).
	StatusUpdateSkipped()
	// StatusUpdatePerformed is called when a status update is actually sent to the
	// API server (after a successful Status().Update).
	StatusUpdatePerformed()
}

// NopStatusUpdateMetrics is a no-op StatusUpdateMetrics implementation.
type NopStatusUpdateMetrics struct{}

// StatusUpdateSkipped implements StatusUpdateMetrics and does nothing.
func (NopStatusUpdateMetrics) StatusUpdateSkipped() {}

// StatusUpdatePerformed implements StatusUpdateMetrics and does nothing.
func (NopStatusUpdateMetrics) StatusUpdatePerformed() {}

// StatusUpdateOption configures DeferStatusUpdate.
type StatusUpdateOption func(*statusUpdateConfig)

type statusUpdateConfig struct {
	metrics StatusUpdateMetrics
}

// WithStatusUpdateMetrics registers a callback fired when the deferred status check
// writes the status (StatusUpdatePerformed) or skips it (StatusUpdateSkipped).
func WithStatusUpdateMetrics(m StatusUpdateMetrics) StatusUpdateOption {
	return func(cfg *statusUpdateConfig) {
		cfg.metrics = m
	}
}

// DeferStatusUpdate snapshots the current object status and returns a deferred
// function that updates the status on the API server if it changed.
// It returns a no-op function when the object has no status.
//
// StatusUpdatePerformed is fired only after a successful write: on error the error
// is returned and no metric fires.
func DeferStatusUpdate(ctx context.Context, c client.Client, o client.Object, logger *logrus.Entry, opts ...StatusUpdateOption) (deferred func() error, err error) {
	cfg := statusUpdateConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}

	if GetObjectStatus(o) == nil {
		return func() error { return nil }, nil
	}

	currentStatus, err := copystructure.Copy(GetObjectStatus(o))
	if err != nil {
		logger.Errorf("Error when get object status: %s", err.Error())
		return nil, errors.Wrap(err, ErrWhenGetObjectStatus.Error())
	}

	return func() error {
		if !reflect.DeepEqual(currentStatus, GetObjectStatus(o)) {
			logger.Debugf("Detect that it need to update status with diff:\n%s", cmp.Diff(currentStatus, GetObjectStatus(o)))
			if err := c.Status().Update(ctx, o); err != nil {
				logger.Errorf("Error when update resource status: %s", err.Error())
				return err
			}
			logger.Debug("Update status successfully")
			if cfg.metrics != nil {
				cfg.metrics.StatusUpdatePerformed()
			}
		} else if cfg.metrics != nil {
			cfg.metrics.StatusUpdateSkipped()
		}
		return nil
	}, nil
}

// IsReconcileIgnored returns true when the object carries the ignoreReconcile annotation.
func IsReconcileIgnored(o client.Object) bool {
	return o.GetAnnotations()[fmt.Sprintf("%s/ignoreReconcile", BaseAnnotation)] == "true"
}
