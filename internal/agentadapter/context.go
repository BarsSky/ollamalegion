// agentadapter/context.go — explicit adapter→core metadata.
//
// Protocol/client adapters may attach normalized task events here. Core code
// (R1053 task contract) must not infer these events from message text itself.
package agentadapter

import (
	"context"
	"net/http"
)

// TaskContext is an explicit task/compaction event from an adapter.
type TaskContext struct {
	TaskID         string
	Goal           string
	Clarifications []string
	Compaction     bool
	NewTask        bool
}

type taskContextKey struct{}

// WithTaskContext attaches explicit adapter metadata to an HTTP request.
func WithTaskContext(r *http.Request, ctx TaskContext) *http.Request {
	if r == nil {
		return nil
	}
	return r.WithContext(context.WithValue(r.Context(), taskContextKey{}, ctx))
}

// TaskContextFromRequest returns explicit adapter metadata, if present.
func TaskContextFromRequest(r *http.Request) (TaskContext, bool) {
	if r == nil {
		return TaskContext{}, false
	}
	v, ok := r.Context().Value(taskContextKey{}).(TaskContext)
	return v, ok
}
