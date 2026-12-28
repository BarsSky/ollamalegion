package balancer

import (
	"testing"
)

func recordIdentityR1218ForTest(id modelIdentityDiagR910) {
	recordModelRequestDiagR910(&ModelRequestDiagR910{
		RequestID: "test-" + id.SessionKey,
		Identity:  id,
	})
}

func TestR1218_IdentityCollisionWarningForSharedFingerprint(t *testing.T) {
	defer ResetModelRequestDiagnosticsR910()
	ResetModelRequestDiagnosticsR910()

	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "fp:same",
		ClientName:        "Cline",
		ChatKey:           "conv:chat-a",
		SessionKey:        "conv:session-a",
	})
	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "fp:same",
		ClientName:        "Cline",
		ChatKey:           "conv:chat-b",
		SessionKey:        "conv:session-b",
	})

	got := ModelIdentityCollisionWarningsR1218(32)
	if len(got) != 1 {
		t.Fatalf("warnings = %+v, want one collision warning", got)
	}
	w := got[0]
	if w.ClientFingerprint != "fp:same" || w.DistinctChats != 2 || w.DistinctSessions != 2 || w.Requests != 2 {
		t.Fatalf("unexpected warning: %+v", w)
	}
	if len(w.ClientNames) != 1 || w.ClientNames[0] != "Cline" {
		t.Fatalf("client names = %v, want [Cline]", w.ClientNames)
	}
}

func TestR1218_IdentityCollisionWarningRequiresNoExplicitClientID(t *testing.T) {
	defer ResetModelRequestDiagnosticsR910()
	ResetModelRequestDiagnosticsR910()

	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "fp:explicit",
		XClientIDPresent:  true,
		ChatKey:           "conv:chat-a",
		SessionKey:        "conv:session-a",
	})
	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "fp:explicit",
		XClientIDPresent:  true,
		ChatKey:           "conv:chat-b",
		SessionKey:        "conv:session-b",
	})

	if got := ModelIdentityCollisionWarningsR1218(32); len(got) != 0 {
		t.Fatalf("explicit X-Client-ID must not warn: %+v", got)
	}
}

func TestR1218_IdentityCollisionWarningNeedsTwoChats(t *testing.T) {
	defer ResetModelRequestDiagnosticsR910()
	ResetModelRequestDiagnosticsR910()

	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "fp:one-chat",
		ChatKey:           "conv:chat-a",
		SessionKey:        "conv:session-a",
	})
	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "fp:one-chat",
		ChatKey:           "conv:chat-a",
		SessionKey:        "conv:session-a",
	})
	recordIdentityR1218ForTest(modelIdentityDiagR910{
		ClientFingerprint: "",
		ChatKey:           "conv:chat-b",
		SessionKey:        "conv:session-b",
	})

	if got := ModelIdentityCollisionWarningsR1218(32); len(got) != 0 {
		t.Fatalf("same chat / empty fingerprint must not warn: %+v", got)
	}
}
