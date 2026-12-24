// task_context_r1053.go — small compatibility boundary for tests and core.
// The explicit task-context type and client adapters live in
// internal/agentadapter; core only consumes the returned metadata.
package balancer

import (
	"net/http"

	"ollama-loadbalancer/internal/agentadapter"
)

type taskContextR1053 = agentadapter.TaskContext

func withTaskContextR1053(r *http.Request, ctx taskContextR1053) *http.Request {
	return agentadapter.WithTaskContext(r, ctx)
}

func taskContextFromRequestR1053(r *http.Request) (taskContextR1053, bool) {
	return agentadapter.TaskContextFromRequest(r)
}
