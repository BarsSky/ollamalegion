package types

import (
	"strings"
	"testing"
)

func TestAdapterHintHeaderRoundTripR1099(t *testing.T) {
	in := AdapterHint{Agent: AdapterAgentCline, StrictAssistant: "Cline/PowerShell hint"}
	raw := EncodeAdapterHintHeader(in)
	if raw == "" {
		t.Fatal("empty encoded header")
	}
	if strings.Contains(raw, "Cline") || strings.Contains(raw, " ") {
		t.Fatalf("payload is not base64url-safe: %q", raw)
	}
	out, err := DecodeAdapterHintHeader(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out == nil || out.Version != AdapterHintVersion || out.Agent != AdapterAgentCline ||
		out.StrictAssistant != in.StrictAssistant {
		t.Fatalf("round trip = %+v", out)
	}
}

func TestAdapterHintHeaderEmptyAndInvalid(t *testing.T) {
	if raw := EncodeAdapterHintHeader(AdapterHint{}); raw != "" {
		t.Fatalf("empty hint encoded as %q", raw)
	}
	if h, err := DecodeAdapterHintHeader(""); err != nil || h != nil {
		t.Fatalf("empty header = %+v err=%v", h, err)
	}
	if _, err := DecodeAdapterHintHeader("not-base64!"); err == nil {
		t.Fatal("invalid base64 accepted")
	}
}
