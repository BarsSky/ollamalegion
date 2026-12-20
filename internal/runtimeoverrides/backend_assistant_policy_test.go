package runtimeoverrides

import "testing"

func TestR1049AssistantPolicyRoundTrip(t *testing.T) {
	s := testStore(t)
	in := map[string]BackendAssistantPolicyRecord{
		"gpu": {Mode: "strict", UpdatedAt: "2026-12-20T19:00:00Z", UpdatedBy: "admin"},
	}
	if err := s.SaveBackendAssistantPoliciesR1049(in); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, exists, err := s.LoadBackendAssistantPoliciesR1049()
	if err != nil || !exists {
		t.Fatalf("load exists=%v err=%v", exists, err)
	}
	if got["gpu"].Mode != "strict" || got["gpu"].UpdatedBy != "admin" {
		t.Fatalf("roundtrip = %+v", got)
	}
}
