//go:build llama_stub

package balancer

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/tokencount"
)

func c3ConfigForBody(body []byte) contextopt.Config {
	cfg := r914ProactiveConfig()
	cfg.MaxPromptTokens = tokencount.EstimateBytes(body) - 1
	return cfg
}

func TestC3_HeaderClientCompactionSkipsAndDisablesAuto(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := c3ConfigForBody(body)
	cfg.Mode = contextopt.ModeAuto
	cfg.ClientsAllow = []string{"Cline"}
	r914SetConfig(t, cfg)
	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Client-Name", "Cline")
	req.Header.Set("X-Session-Id", "c3-header-session")
	req.Header.Set("X-Client-Compaction", "1")
	got, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if applied || string(got) != string(body) {
		t.Fatal("header self-compaction did not skip optimizer")
	}
	if rt := contextopt.RuntimeSnapshot(); rt.SelfCompactionDetected != 1 || rt.LastSkipReason != "header" {
		t.Fatalf("runtime = %+v", rt)
	}
	if allowed := contextopt.Default().Current().AllowsClient("Cline"); !allowed {
		t.Fatal("config allowlist changed")
	}
	if _, ok := contextopt.Default().ClientSelfCompaction("Cline"); !ok {
		t.Fatal("client auto-suppression not recorded")
	}
	// Следующий запрос без заголовка всё равно не обрабатывается: auto для
	// клиента погас.
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.Header.Set("X-Client-Name", "Cline")
	req2.Header.Set("X-Session-Id", "c3-header-session")
	got, applied = p.applyContextOptimizerR914(req2, "b1", "m", body)
	if applied || string(got) != string(body) {
		t.Fatal("auto was not disabled for the self-compacting client")
	}
}

func TestC3_BodyMarkerSkipsOptimizer(t *testing.T) {
	contextopt.ResetRuntimeStats()
	msgs := r914LongHistory()
	msgs[0] = r914Msg("system", "Summary: the client compacted its own history")
	body := r914Body(t, msgs)
	cfg := c3ConfigForBody(body)
	cfg.Mode = contextopt.ModeOn
	r914SetConfig(t, cfg)
	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Client-Name", "Cline")
	req.Header.Set("X-Session-Id", "c3-marker-session")
	got, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if applied || string(got) != string(body) {
		t.Fatal("client compaction marker did not skip optimizer")
	}
	if rt := contextopt.RuntimeSnapshot(); rt.SelfCompactionDetected != 1 || rt.LastSkipReason != "marker" {
		t.Fatalf("runtime = %+v", rt)
	}
}

func TestC3_HistoryShrinkSkipsAndSuppressesClient(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := c3ConfigForBody(body)
	cfg.Mode = contextopt.ModeAuto
	cfg.ClientsAllow = []string{"Cline"}
	r914SetConfig(t, cfg)
	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Client-Name", "Cline")
	req.Header.Set("X-Session-Id", "c3-shrink-session")
	if _, applied := p.applyContextOptimizerR914(req, "b1", "m", body); !applied {
		t.Fatal("first request should have been trimmed")
	}
	// История сократилась при том же ключе сессии — это признак клиентского
	// сжатия; оптимизатор обязан уступить.
	shorter := r914Body(t, []map[string]interface{}{
		r914Msg("system", "short system"),
		r914Msg("user", "short latest"),
	})
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.Header.Set("X-Client-Name", "Cline")
	req2.Header.Set("X-Session-Id", "c3-shrink-session")
	got, applied := p.applyContextOptimizerR914(req2, "b1", "m", shorter)
	if applied || string(got) != string(shorter) {
		t.Fatal("history shrink did not skip optimizer")
	}
	if rt := contextopt.RuntimeSnapshot(); rt.SelfCompactionDetected != 1 || rt.LastSkipReason != "history_shrunk" {
		t.Fatalf("runtime = %+v", rt)
	}
	if _, ok := contextopt.Default().ClientSelfCompaction("Cline"); !ok {
		t.Fatal("auto suppression missing after history shrink")
	}
	// Даже длинная история после этого не обрабатывается в auto.
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req3.Header.Set("X-Client-Name", "Cline")
	req3.Header.Set("X-Session-Id", "c3-shrink-session")
	if _, applied := p.applyContextOptimizerR914(req3, "b1", "m", body); applied {
		t.Fatal("auto processed a self-compacting client again")
	}
}

func TestC3_NonCompactionHeaderZeroDoesNotSkip(t *testing.T) {
	contextopt.ResetRuntimeStats()
	body := r914Body(t, r914LongHistory())
	cfg := c3ConfigForBody(body)
	cfg.Mode = contextopt.ModeOn
	r914SetConfig(t, cfg)
	p := &Proxy{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Client-Name", "Cline")
	req.Header.Set("X-Client-Compaction", "0")
	got, applied := p.applyContextOptimizerR914(req, "b1", "m", body)
	if !applied || string(got) == string(body) {
		t.Fatal("header 0 incorrectly skipped optimizer")
	}
	if !strings.Contains(string(got), contextopt.CompactedMarker) {
		t.Fatal("marker missing after normal compaction")
	}
}
