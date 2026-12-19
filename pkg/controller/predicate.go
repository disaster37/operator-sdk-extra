package controller

import (
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// PredicateEventUpdate is the event type reported to PredicateMetrics when an
// update event is filtered out. With a generation-changed predicate, create,
// delete and generic events always pass, so only updates can be filtered.
const PredicateEventUpdate = "update"

// PredicateMetrics receives callbacks when events are filtered out by the predicate.
type PredicateMetrics interface {
	// EventFiltered is called with one of the PredicateEvent* constants when the
	// predicate rejects an event.
	EventFiltered(eventType string)
}

// NopPredicateMetrics is a no-op PredicateMetrics implementation.
type NopPredicateMetrics struct{}

// EventFiltered implements PredicateMetrics and does nothing.
func (NopPredicateMetrics) EventFiltered(string) {}

// PredicateOption configures NewGenerationChangedPredicate.
type PredicateOption func(*predicateConfig)

type predicateConfig struct {
	metrics PredicateMetrics
}

// WithPredicateMetrics registers a callback invoked for every filtered-out event.
func WithPredicateMetrics(m PredicateMetrics) PredicateOption {
	return func(cfg *predicateConfig) {
		cfg.metrics = m
	}
}

// generationChangedPredicate wraps predicate.GenerationChangedPredicate and reports
// filtered update events to the optional metrics callback.
// Create/Delete/Generic are promoted from the embedded predicate, so they always pass.
type generationChangedPredicate struct {
	predicate.GenerationChangedPredicate
	metrics PredicateMetrics
}

var _ predicate.Predicate = generationChangedPredicate{}

// Update lets the event through only when metadata.generation changed, reporting
// the filtered event to the metrics callback when it does not.
func (p generationChangedPredicate) Update(e event.UpdateEvent) bool {
	ok := p.GenerationChangedPredicate.Update(e)
	if !ok && p.metrics != nil {
		p.metrics.EventFiltered(PredicateEventUpdate)
	}
	return ok
}

// NewGenerationChangedPredicate returns a predicate.Predicate that lets update
// events through only when metadata.generation changed (create/delete/generic
// always pass), with an optional metrics callback for filtered events.
//
// With no options it behaves exactly like predicate.GenerationChangedPredicate{}.
func NewGenerationChangedPredicate(opts ...PredicateOption) predicate.Predicate {
	cfg := predicateConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}
	return generationChangedPredicate{
		GenerationChangedPredicate: predicate.GenerationChangedPredicate{},
		metrics:                    cfg.metrics,
	}
}
