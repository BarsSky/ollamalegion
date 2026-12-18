package balancer

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR910_DiagnosticsGetOwnerResolvedAndDecision — диагностика запроса
// дополняется владельцем копии, финальными resolved-параметрами с источниками
// и машинным решением хода; при LB_REQUEST_TRACE=off это должно попасть в
// кольцо, а не теряться на финише.
func TestR910_DiagnosticsGetOwnerResolvedAndDecision(t *testing.T) {
	ResetModelRequestDiagnosticsR910()
	t.Cleanup(ResetModelRequestDiagnosticsR910)
	p := &Proxy{config: &types.LoadBalancerConfig{}}
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{ID: "chat-1", Key: "chat:owner", Source: "test"})
	p.RecordLoadProvenance("b1", "m", loadProvenance{
		"batchSize":     {Value: 512, Source: LoadSourceRequest},
		"contextPerSeq": {Value: 131072, Source: LoadSourceProfile},
		"parallel":      {Value: 1, Source: LoadSourceAutoloadPolicy},
	})
	body := []byte(`{"model":"m","messages":[]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req = withChatScopeR910(req)
	setChatIdentityInContextR910(req.Context(), ChatIdentityR910{ID: "chat-1", Key: "chat:owner", Source: "test"})
	req = withModelRequestDiagHolderR910(req)
	parsed := &parsedRequest{Model: "m", RawBody: body, NumCtx: 0}
	p.captureModelRequestDiagR910(req, parsed, "rid-enrich")
	p.decorateModelRequestDiagR910(req.Context(), "b1", "m", &ResolvedLoadSpec{
		Origin: LoadOriginRequest,
	})
	setModelRequestDiagDecisionR910(req.Context(), "owner_shape_reload")

	d := modelRequestDiagR910FromContext(req.Context())
	if d == nil {
		t.Fatal("diagnostic record not captured")
	}
	if d.Owner == nil || d.Owner["chatId"] != "chat-1" {
		t.Fatalf("owner not enriched: %+v", d.Owner)
	}
	if d.LoadOrigin != LoadOriginRequest {
		t.Fatalf("load origin = %q", d.LoadOrigin)
	}
	if d.Resolved["batchSize"] == nil || d.Resolved["contextPerSeq"] == nil {
		t.Fatalf("resolved not enriched: %+v", d.Resolved)
	}
	if d.ResolvedFrom["contextPerSeq"] != LoadSourceProfile || d.ResolvedFrom["parallel"] != LoadSourceAutoloadPolicy {
		t.Fatalf("resolved sources = %+v", d.ResolvedFrom)
	}
	if d.Decision != "owner_shape_reload" {
		t.Fatalf("decision = %q", d.Decision)
	}
	// Кольцо содержит уже обогащённую запись (а не только ingress-снимок).
	found := false
	for _, rec := range ModelRequestDiagnosticsR910(32) {
		if rec.RequestID == "rid-enrich" {
			found = true
			if rec.Owner == nil || rec.Decision != "owner_shape_reload" {
				t.Fatalf("ring record not enriched: %+v", rec)
			}
		}
	}
	if !found {
		t.Fatal("diag record not in ring")
	}
}
