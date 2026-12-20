package helper

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"k8s.io/client-go/util/workqueue"
)

func TestDefaultControllerRateLimiterUnit(t *testing.T) {
	t.Run("returns a non-nil rate limiter", func(t *testing.T) {
		limiter := DefaultControllerRateLimiter[string]()
		assert.NotNil(t, limiter)
	})

	t.Run("returns correct type", func(t *testing.T) {
		limiter := DefaultControllerRateLimiter[string]()
		assert.IsType(t, &workqueue.TypedMaxOfRateLimiter[string]{}, limiter)
	})

	t.Run("rate limiter works correctly", func(t *testing.T) {
		limiter := DefaultControllerRateLimiter[string]()

		item := "test-item"

		delay := limiter.When(item)
		assert.NotNil(t, delay)

		limiter.Forget(item)
		assert.Equal(t, 0, limiter.NumRequeues(item))

		delay = limiter.When(item)
		assert.NotNil(t, delay)
		delay2 := limiter.When(item)
		assert.GreaterOrEqual(t, delay2, delay)

		limiter.Forget(item)
		assert.Equal(t, 0, limiter.NumRequeues(item))
	})
}

func TestRateLimiterDefaultConstantsUnit(t *testing.T) {
	assert.Equal(t, time.Second, DefaultRateLimiterBaseDelay)
	assert.Equal(t, 1000*time.Second, DefaultRateLimiterMaxDelay)
	assert.Equal(t, 10.0, DefaultRateLimiterQPS)
	assert.Equal(t, 100, DefaultRateLimiterBurst)
}

func TestNewControllerRateLimiterUnit(t *testing.T) {
	const item = "test-item"

	t.Run("exponential backoff grows then caps", func(t *testing.T) {
		// Huge qps so the token bucket never interferes with the measured delays.
		limiter := NewControllerRateLimiter[string](time.Millisecond, 5*time.Millisecond, 1e9, 1000)

		assert.GreaterOrEqual(t, limiter.When(item), 1*time.Millisecond)
		assert.GreaterOrEqual(t, limiter.When(item), 2*time.Millisecond)

		// Exhaust the growth: 1ms doubling on each failure, capped at maxDelay.
		for i := 0; i < 28; i++ {
			limiter.When(item)
		}

		delay := limiter.When(item)
		assert.GreaterOrEqual(t, delay, 5*time.Millisecond)
		assert.Less(t, delay, 6*time.Millisecond)
	})

	t.Run("forget resets the backoff", func(t *testing.T) {
		limiter := NewControllerRateLimiter[string](time.Millisecond, 5*time.Millisecond, 1e9, 1000)

		limiter.When(item)
		limiter.When(item)
		assert.Equal(t, 2, limiter.NumRequeues(item))

		limiter.Forget(item)
		assert.Equal(t, 0, limiter.NumRequeues(item))

		assert.GreaterOrEqual(t, limiter.When(item), 1*time.Millisecond)
		assert.Equal(t, 1, limiter.NumRequeues(item))
	})
}
