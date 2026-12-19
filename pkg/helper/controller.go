package helper

import (
	"time"

	"golang.org/x/time/rate"
	"k8s.io/client-go/util/workqueue"
)

const (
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

// DefaultControllerRateLimiter is default rate limit to avoid burst the kubeapi-server
func DefaultControllerRateLimiter[T comparable]() workqueue.TypedRateLimiter[T] {
	return NewControllerRateLimiter[T](DefaultRateLimiterBaseDelay, DefaultRateLimiterMaxDelay, DefaultRateLimiterQPS, DefaultRateLimiterBurst)
}
