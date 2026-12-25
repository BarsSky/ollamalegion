package main

import (
	"testing"

	"ollama-loadbalancer/internal/cppbackend"
)

func rpcStatusR1125(running, listening, restarting bool) cppbackend.RPCServerStatus {
	return cppbackend.RPCServerStatus{
		Enabled:    true,
		Running:    running,
		Listening:  listening,
		Restarting: restarting,
	}
}

func rpcLineR1125(at, text string) cppbackend.RPCServerLogLine {
	return cppbackend.RPCServerLogLine{At: at, Text: text}
}

func TestRPCLogSummaryR1125_BusyIsNotDown(t *testing.T) {
	lines := []cppbackend.RPCServerLogLine{
		rpcLineR1125("2026-12-25T09:55:51Z", "Accepted client connection"),
	}
	got := summarizeRPCLogR1125(lines, rpcStatusR1125(true, false, false), 0)
	if got.State != "busy" {
		t.Fatalf("state=%q, want busy (single open RPC connection, probe timeout is expected)", got.State)
	}
	if got.OpenConnections != 1 || got.Accepted != 1 || got.Closed != 0 {
		t.Fatalf("open/accepted/closed = %d/%d/%d, want 1/1/0",
			got.OpenConnections, got.Accepted, got.Closed)
	}
	if got.LastAcceptedAt != "2026-12-25T09:55:51Z" {
		t.Fatalf("lastAcceptedAt=%q", got.LastAcceptedAt)
	}
}

func TestRPCLogSummaryR1125_IdleAfterClose(t *testing.T) {
	lines := []cppbackend.RPCServerLogLine{
		rpcLineR1125("t1", "Accepted client connection"),
		rpcLineR1125("t2", "Client connection closed"),
	}
	got := summarizeRPCLogR1125(lines, rpcStatusR1125(true, true, false), 0)
	if got.State != "idle" || got.OpenConnections != 0 {
		t.Fatalf("state/open=%s/%d, want idle/0", got.State, got.OpenConnections)
	}
	if got.Accepted != 1 || got.Closed != 1 || got.LastClosedAt != "t2" {
		t.Fatalf("accepted/closed/lastClosed = %d/%d/%q", got.Accepted, got.Closed, got.LastClosedAt)
	}
}

func TestRPCLogSummaryR1125_DownAndRestarting(t *testing.T) {
	if s := summarizeRPCLogR1125(nil, rpcStatusR1125(false, false, false), 0).State; s != "down" {
		t.Fatalf("not running: state=%q, want down", s)
	}
	if s := summarizeRPCLogR1125(nil, rpcStatusR1125(false, false, true), 0).State; s != "restarting" {
		t.Fatalf("restarting: state=%q, want restarting", s)
	}
	st := rpcStatusR1125(true, false, false)
	if s := summarizeRPCLogR1125(nil, st, 3).State; s != "unknown" {
		t.Fatalf("truncated log with no open connection: state=%q, want unknown", s)
	}
}

func TestRPCLogSummaryR1125_DisabledAndUnavailable(t *testing.T) {
	disabled := rpcStatusR1125(false, false, false)
	disabled.Enabled = false
	if s := summarizeRPCLogR1125(nil, disabled, 0).State; s != "disabled" {
		t.Fatalf("disabled: state=%q", s)
	}
	if s := summarizeRPCLogR1125(nil, rpcStatusR1125(true, false, false), 0).State; s != "unavailable" {
		t.Fatalf("alive but not listening/no connection: state=%q, want unavailable", s)
	}
}

func TestRPCLogSummaryR1125_ErrorsHaveNoPromptText(t *testing.T) {
	lines := []cppbackend.RPCServerLogLine{
		rpcLineR1125("t1", "recv returned 0 (peer closed?)"),
		rpcLineR1125("t2", "Remote RPC server crashed or returned malformed response"),
	}
	got := summarizeRPCLogR1125(lines, rpcStatusR1125(true, false, false), 0)
	if len(got.Errors) != 1 {
		t.Fatalf("errors=%v, want exactly the crash line", got.Errors)
	}
	if got.Errors[0].Text != "Remote RPC server crashed or returned malformed response" {
		t.Fatalf("unexpected error line: %q", got.Errors[0].Text)
	}
	if got.State != "unavailable" {
		t.Fatalf("state=%q, want unavailable (no open connection, port not listening)", got.State)
	}
}
