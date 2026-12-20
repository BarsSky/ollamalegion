// task_context_r1053.go — R1053: explicit task metadata for R900.
//
// Core task-contract code must not infer a task or compaction from message
// text. Protocol/client adapters attach this metadata explicitly; if it is
// absent, task contract injection is a no-op.
package balancer

import (
	"context"
	"net/http"
)

// taskContextR1053 is the adapter-provided task event for the core layer.
// Only adapters that understand a concrete protocol populate it.
type taskContextR1053 struct {
	TaskID         string
	Goal           string
	Clarifications []string
	// Compaction marks an explicit request to re-inject the stored task
	// contract after a client-side context compaction.
	Compaction bool
	// NewTask starts/replaces the ledger entry for TaskID (or the client key).
	NewTask bool
}

type taskContextKeyR1053 struct{}

// withTaskContextR1053 attaches explicit adapter metadata to an HTTP request.
// It is an internal adapter→core boundary, not a client-controlled body field.
func withTaskContextR1053(r *http.Request, ctx taskContextR1053) *http.Request {
	if r == nil {
		return nil
	}
	return r.WithContext(context.WithValue(r.Context(), taskContextKeyR1053{}, ctx))
}

func taskContextFromRequestR1053(r *http.Request) (taskContextR1053, bool) {
	if r == nil {
		return taskContextR1053{}, false
	}
	v, ok := r.Context().Value(taskContextKeyR1053{}).(taskContextR1053)
	return v, ok
}
