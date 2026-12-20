package controller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// recordingPredicateMetrics records the event types reported by the predicate.
type recordingPredicateMetrics struct {
	filtered []string
}

func (m *recordingPredicateMetrics) EventFiltered(eventType string) {
	m.filtered = append(m.filtered, eventType)
}

func newGenerationChangedConfigMap(generation int64) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "test",
			Namespace:  "default",
			Generation: generation,
		},
	}
}

func TestNewGenerationChangedPredicateDefaults(t *testing.T) {
	p := NewGenerationChangedPredicate()

	assert.Implements(t, (*predicate.Predicate)(nil), p)

	cm := newGenerationChangedConfigMap(1)

	assert.True(t, p.Create(event.CreateEvent{Object: cm}))
	assert.True(t, p.Delete(event.DeleteEvent{Object: cm}))
	assert.True(t, p.Generic(event.GenericEvent{Object: cm}))

	// Unchanged generation is filtered out (no metrics registered: no panic).
	assert.False(t, p.Update(event.UpdateEvent{
		ObjectOld: newGenerationChangedConfigMap(1),
		ObjectNew: newGenerationChangedConfigMap(1),
	}))

	// Changed generation is accepted.
	assert.True(t, p.Update(event.UpdateEvent{
		ObjectOld: newGenerationChangedConfigMap(1),
		ObjectNew: newGenerationChangedConfigMap(2),
	}))
}

func TestNewGenerationChangedPredicateWithMetrics(t *testing.T) {
	metrics := &recordingPredicateMetrics{}
	p := NewGenerationChangedPredicate(WithPredicateMetrics(metrics))

	cm := newGenerationChangedConfigMap(1)

	// Accepted update: no callback.
	assert.True(t, p.Update(event.UpdateEvent{
		ObjectOld: newGenerationChangedConfigMap(1),
		ObjectNew: newGenerationChangedConfigMap(2),
	}))
	assert.Empty(t, metrics.filtered)

	// Filtered update: one callback.
	assert.False(t, p.Update(event.UpdateEvent{
		ObjectOld: newGenerationChangedConfigMap(1),
		ObjectNew: newGenerationChangedConfigMap(1),
	}))
	assert.Equal(t, []string{PredicateEventUpdate}, metrics.filtered)

	// Create/Delete/Generic always pass and never report.
	assert.True(t, p.Create(event.CreateEvent{Object: cm}))
	assert.True(t, p.Delete(event.DeleteEvent{Object: cm}))
	assert.True(t, p.Generic(event.GenericEvent{Object: cm}))
	assert.Len(t, metrics.filtered, 1)
}

func TestNopPredicateMetrics(t *testing.T) {
	var m PredicateMetrics = NopPredicateMetrics{}

	assert.NotPanics(t, func() {
		m.EventFiltered(PredicateEventUpdate)
	})
}

func TestNewGenerationChangedPredicateNilOldObject(t *testing.T) {
	// A nil old object is filtered out by the embedded predicate.
	p := NewGenerationChangedPredicate()

	assert.False(t, p.Update(event.UpdateEvent{ObjectNew: newGenerationChangedConfigMap(1)}))
}
