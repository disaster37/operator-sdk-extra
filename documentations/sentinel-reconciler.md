# Sentinel reconciler

A sentinel watches a resource managed by another controller and reconciles
children based on its annotations or labels. Use `NewBasicSentinelReconciler`
when owner references and Kubernetes garbage collection are sufficient.

## Opting into cleanup before parent deletion

Use a qualified finalizer name owned by your controller. Supply a selector
that identifies which parents need cleanup.

```go
matches := func(parent client.Object) bool {
    return parent.GetAnnotations()["example.org/templates"] != ""
}
sentinel := controller.NewBasicSentinelReconcilerWithFinalizer(
    k8sClient, "templates", "example.org/cleanup", matches, logger, recorder,
)
```

The selector controls registration only. A matching parent is updated and
requeued before the first normal reconciliation. An empty finalizer name
keeps the original behavior. Supply a non-nil selector for a non-empty name.

Ensure the controller can update the parent and delete its children. Watch
updates to objects carrying your finalizer even if their marker disappears.
The deletion timestamp arrives as an update while the parent still exists.

## Cleanup contract

* Once deletion starts, the sentinel only handles parents carrying its own
  finalizer. Neither a missing marker nor the ignore-reconcile annotation
  can prevent that cleanup.
* `Configure` and `Read` run before cleanup. Return a complete
  `SentinelRead` with only the children this controller owns in its current
  sets. Use an empty read when none remain. A failed read, a nil read, or a
  request to requeue leaves the finalizer in place.
* The sentinel skips the normal diff and calls `Delete` once per current
  child. Expected-only objects are left alone. A missing child does not
  stop cleanup of the others. Make deletion idempotent, as a later attempt
  can encounter children already deleted.
* Only after successful cleanup does the sentinel remove its own finalizer.
  A conflicting parent update goes through `OnError` for retry. A parent
  that has already disappeared requires no further work.
