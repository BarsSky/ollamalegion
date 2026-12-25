// rpc_log_summary.go — R1125: worker-side structured state of the RPC server
// from its own logs, without any request/response text.
//
// The RPC server is single-session: while it is serving a loaded model's layers
// its TCP port does not answer a second probe. That is why "listening=false"
// is ambiguous without the process log. This summary separates the facts we
// can prove from the log:
//
//	busy      — process alive and at least one accepted connection is open;
//	idle      — process alive, no open connection, port answers;
//	unavailable — process alive, no open connection, port does not answer;
//	down      — process not running (no pending restart);
//	restarting — supervisor is bringing the process back;
//	disabled  — RPC server is not enabled in this worker.
//
// The open-connection count is an estimate from the bounded log tail. If the
// ring dropped lines, `logTruncated` says so and the state falls back to
// "unknown" when the log cannot explain the port.
package main

import (
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
)

type rpcLogSummaryR1125 struct {
	State           string                        `json:"state"`
	Accepted        int                           `json:"accepted"`
	Closed          int                           `json:"closed"`
	OpenConnections int                           `json:"openConnections"`
	LastAcceptedAt  string                        `json:"lastAcceptedAt,omitempty"`
	LastClosedAt    string                        `json:"lastClosedAt,omitempty"`
	Errors          []cppbackend.RPCServerLogLine `json:"errors,omitempty"`
	LogTruncated    bool                          `json:"logTruncated"`
}

func summarizeRPCLogR1125(lines []cppbackend.RPCServerLogLine, st cppbackend.RPCServerStatus, dropped int) rpcLogSummaryR1125 {
	out := rpcLogSummaryR1125{LogTruncated: dropped > 0}
	open := 0
	for _, line := range lines {
		text := strings.TrimSpace(line.Text)
		lower := strings.ToLower(text)
		switch {
		case strings.Contains(text, "Accepted client connection"):
			out.Accepted++
			open++
			out.LastAcceptedAt = line.At
		case strings.Contains(text, "Client connection closed"):
			out.Closed++
			if open > 0 {
				open--
			}
			out.LastClosedAt = line.At
		}
		if isRPCLogErrorLineR1125(lower) && len(out.Errors) < 8 {
			out.Errors = append(out.Errors, line)
		}
	}
	out.OpenConnections = open

	switch {
	case !st.Enabled:
		out.State = "disabled"
	case st.Restarting:
		out.State = "restarting"
	case !st.Running:
		out.State = "down"
	case open > 0:
		out.State = "busy"
	case st.Listening:
		out.State = "idle"
	case out.LogTruncated:
		out.State = "unknown"
	default:
		out.State = "unavailable"
	}
	return out
}

func isRPCLogErrorLineR1125(lower string) bool {
	for _, marker := range []string{
		"segmentation fault", "crashed", "abort", "timeout", "timed out",
		"connection refused", "unavailable", "error", "failed", "fail:",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
