package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/logger"
)

// R1241: cppworker's per-session batched telemetry must survive the poller
// into the balancer's model snapshot (and therefore /api/v1/cluster and the
// diagnostics archive). No prompt text or request body is carried.
func TestR1241_PollerDecodesBatchedSessions(t *testing.T) {
	logger.Init("error")
	fake := &r45FakeCppWorker{
		modelsJSON: `{"count":1,"models":[{"name":"qwen4","state":"loaded","context_size":80000,` +
			`"batchedSessions":[{"id":7,"seqId":1,"phase":"decode","promptTokens":80000,` +
			`"generatedTokens":12,"maxTokens":256,"prefillDone":true,"reasoning":false,` +
			`"startedAt":"2026-12-28T12:00:00Z","lastTokenAt":"2026-12-28T12:00:01Z"}]}]}`,
		progressJSON: `{"count":0,"models":[]}`,
	}
	proxy, _ := r45BuildProxyWithFakeCppWorker(t, fake)
	poller := newLlamaCppMetricsPoller(proxy)
	poller.interval = 1
	poller.fastInterval = 1
	poller.pollAll()

	lm, ok := r45LlamaMetrics(proxy, "fake-1")
	if !ok || lm == nil || len(lm.LoadedModels) != 1 {
		t.Fatalf("metrics/loaded model missing: ok=%v lm=%+v", ok, lm)
	}
	sessions := lm.LoadedModels[0].BatchedSessions
	if len(sessions) != 1 {
		t.Fatalf("batchedSessions = %+v, want one", sessions)
	}
	if sessions[0].SeqID != 1 || sessions[0].Phase != "decode" ||
		sessions[0].PromptTokens != 80000 || sessions[0].GeneratedTokens != 12 {
		t.Fatalf("batched session telemetry = %+v", sessions[0])
	}
}
