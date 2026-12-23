package api

import (
	"testing"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/types"
)

// R1109: ручной apply/reload — операторская смена конфигурации. Старый
// chat-owner не должен переживать её и оставаться «владельцем» в мониторе.
func TestR1109_ManualProfileReloadClearsChatOwnership(t *testing.T) {
	srv, _ := mockReloadCapture(t)
	host, port := splitHostPortTest(t, srv.URL)

	proxy := &balancer.Proxy{}
	chat := balancer.ChatIdentityR910{ID: "chat-1", Key: "chat:owner", Source: "test"}
	if !proxy.AssignModelOwnershipR910("b1", "m", chat) {
		t.Fatal("failed to seed chat ownership")
	}
	if _, ok := proxy.ModelOwnershipR910("b1", "m"); !ok {
		t.Fatal("chat ownership not seeded")
	}

	s := &Server{proxy: proxy}
	if _, err := s.reloadModelOnCppWorker(
		types.Backend{ID: "b1", Host: host, CppWorkerPort: port},
		"m",
		types.LlamaCppModelProfile{ContextLength: 32768},
	); err != nil {
		t.Fatalf("manual reload failed: %v", err)
	}
	if owner, ok := proxy.ModelOwnershipR910("b1", "m"); ok {
		t.Fatalf("chat ownership survived manual apply/reload: %+v", owner)
	}
}
