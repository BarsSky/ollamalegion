package types

import "testing"

func TestRuntimePolicyHeaderRoundTripR1061(t *testing.T) {
	limit := 5
	in := RuntimePolicy{
		AssistantPolicy: AssistantPolicyStrict,
		ToolLoopGuard:   &ToolLoopGuardPolicy{Mode: ToolLoopGuardModeShadow, Limit: &limit},
		ClientGuidance:  ClientGuidanceModeOff,
	}
	raw := EncodeRuntimePolicyHeader(in)
	if raw == "" {
		t.Fatal("encoded header is empty")
	}
	out, err := DecodeRuntimePolicyHeader(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out == nil || out.Version != RuntimePolicyVersion {
		t.Fatalf("version = %+v", out)
	}
	if out.AssistantPolicy != AssistantPolicyStrict ||
		out.ToolLoopGuard == nil || out.ToolLoopGuard.Mode != ToolLoopGuardModeShadow ||
		out.ToolLoopGuard.Limit == nil || *out.ToolLoopGuard.Limit != 5 ||
		out.ClientGuidance != ClientGuidanceModeOff {
		t.Fatalf("round trip = %+v", out)
	}
}

func TestRuntimePolicyHeaderEmptyAndInvalid(t *testing.T) {
	if p, err := DecodeRuntimePolicyHeader(""); err != nil || p != nil {
		t.Fatalf("empty header: p=%+v err=%v", p, err)
	}
	if _, err := DecodeRuntimePolicyHeader("not-base64!"); err == nil {
		t.Fatal("invalid base64 was accepted")
	}
	if got := NormalizeToolLoopGuardMode("shadow"); got != ToolLoopGuardModeShadow {
		t.Fatalf("normalize mode = %q", got)
	}
	if got := NormalizeToolLoopGuardMode("garbage"); got != "" {
		t.Fatalf("invalid mode = %q", got)
	}
	if got := NormalizeClientGuidanceMode("OFF"); got != ClientGuidanceModeOff {
		t.Fatalf("normalize guidance = %q", got)
	}
}
