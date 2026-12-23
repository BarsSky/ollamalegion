//go:build llama_stub

package balancer

import (
	"net/http/httptest"
	"testing"
	"time"

	"ollama-loadbalancer/pkg/types"
)

func sharedSlotPlanR1109Test() *types.SlotPlan {
	return &types.SlotPlan{
		Version:  types.SlotPlanVersion,
		TotalCtx: 32768,
		Classes: []types.SlotPlanClass{
			{Name: "agent", Count: 1, Ctx: 16384},
			{Name: "chat", Count: 2, Ctx: 8192},
		},
	}
}

func TestR1109_SharedSlotPlanHasNoChatOwner(t *testing.T) {
	plan := sharedSlotPlanR1109Test()
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"shared": {Pinned: true, SlotPlan: plan},
		},
	}}
	chat := ChatIdentityR910{ID: "chat-1", Key: "chat:one", Source: "test"}
	p.claimModelOwnershipForLoadR1109("b1", "shared", chat, plan)

	owner, ok := p.ModelOwnershipR910("b1", "shared")
	if !ok {
		t.Fatal("shared load initiator not recorded")
	}
	if owner.Mode != modelOwnershipModeSharedR1109 || owner.ConfigAuthority != modelConfigAuthorityOperatorR1109 {
		t.Fatalf("owner mode=%q authority=%q, want shared/operator", owner.Mode, owner.ConfigAuthority)
	}
	if ownershipChatPrivilegesActiveR910(owner, chat.Key) {
		t.Fatal("shared copy granted exclusive chat privileges")
	}
	if p.AssignModelOwnershipR910("b1", "shared", ChatIdentityR910{ID: "chat-2", Key: "chat:two"}) {
		t.Fatal("manual chat owner assignment accepted for shared slot plan")
	}
	if p.setModelOwnershipReasoningR910("b1", "shared", chat.Key, true, "test") {
		t.Fatal("shared initiator changed global owner reasoning")
	}
}

func TestR1109_ExclusiveLeaseIsRequiredForPrivileges(t *testing.T) {
	p := &Proxy{}
	chat := ChatIdentityR910{ID: "chat-1", Key: "chat:one", Source: "test"}
	p.claimModelOwnershipR910("b1", "m", chat)
	owner, ok := p.ModelOwnershipR910("b1", "m")
	if !ok {
		t.Fatal("ownership not recorded")
	}
	if !ownershipChatPrivilegesActiveR910(owner, chat.Key) {
		t.Fatal("fresh exclusive owner has no privileges")
	}
	p.modelOwnersMu.Lock()
	rec := p.modelOwners[modelOwnershipKeyR910("b1", "m")]
	rec.LeaseUntil = time.Now().Add(-time.Minute)
	p.modelOwners[modelOwnershipKeyR910("b1", "m")] = rec
	p.modelOwnersMu.Unlock()
	owner, _ = p.ModelOwnershipR910("b1", "m")
	if ownershipChatPrivilegesActiveR910(owner, chat.Key) {
		t.Fatal("expired lease still granted exclusive privileges")
	}
}

func TestR1109_SessionExposesSharedRoles(t *testing.T) {
	plan := sharedSlotPlanR1109Test()
	sm := NewSessionManagerWithTTL(15*time.Minute, 5*time.Minute)
	defer sm.Stop()
	chat := ChatIdentityR910{ID: "chat-1", Key: "chat:one", Source: "test"}
	sm.Set("sess-1", "b1", "shared", "openwebui", "10.0.0.1", "ua")
	sm.SetChatIdentity("sess-1", chat)
	p := &Proxy{
		config: &types.LoadBalancerConfig{
			LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
				"shared": {Pinned: true, SlotPlan: plan},
			},
		},
		sessionMgr: sm,
	}
	p.claimModelOwnershipForLoadR1109("b1", "shared", chat, plan)

	sessions := p.GetSessionSnapshotsR910()
	if len(sessions) != 1 {
		t.Fatalf("sessions=%d, want 1", len(sessions))
	}
	s := sessions[0]
	if s.OwnershipMode != modelOwnershipModeSharedR1109 ||
		s.ConfigAuthority != modelConfigAuthorityOperatorR1109 {
		t.Fatalf("mode=%q authority=%q, want shared/operator", s.OwnershipMode, s.ConfigAuthority)
	}
	if s.LoadInitiatorChatID != "chat-1" || s.LoadInitiatorChatKey != "chat:one" {
		t.Fatalf("load initiator lost: %+v", s)
	}
	if s.IsModelOwner || s.ModelOwnerChatID != "" {
		t.Fatalf("shared session exposed chat owner: %+v", s)
	}
}

func TestR1109_SharedCopyWindowMutationIsBlockedForClients(t *testing.T) {
	plan := sharedSlotPlanR1109Test()
	p := &Proxy{config: &types.LoadBalancerConfig{
		LlamaCppModelProfiles: map[string]types.LlamaCppModelProfile{
			"shared": {Pinned: true, SlotPlan: plan},
		},
	}}
	owner, _, blocked := p.ownerWindowMutationBlockedR910(httptest.NewRequest("POST", "/api/chat", nil).Context(), "b1", "shared")
	if !blocked || owner.Mode != modelOwnershipModeSharedR1109 {
		t.Fatalf("shared window mutation: owner=%+v blocked=%v, want shared/blocked", owner, blocked)
	}
}

func TestR1109_R900PartialGPULayersAreAdvisoryWithoutConfiguredLock(t *testing.T) {
	partial := loadPlanR900{Mode: loadPlanPartialCPU, GPULayers: 14, NLayers: 34}
	if gl, use, advisory := partialGPULayersForLoadR1109(partial, false, 0, true); use || !advisory || gl != 0 {
		t.Fatalf("unconfigured local partial plan fixed GPU layers: (%d, %v, %v), want (0, false, true)", gl, use, advisory)
	}
	if gl, use, advisory := partialGPULayersForLoadR1109(partial, true, 10, true); !use || advisory || gl != 10 {
		t.Fatalf("configured partial layers = (%d, %v, %v), want (10, true, false)", gl, use, advisory)
	}
	if gl, use, advisory := partialGPULayersForLoadR1109(partial, false, 0, false); !use || advisory || gl != 14 {
		t.Fatalf("RPC/donor partial plan lost GPU layers: (%d, %v, %v), want (14, true, false)", gl, use, advisory)
	}
	full := loadPlanR900{Mode: loadPlanFullGPU, GPULayers: 34, NLayers: 34}
	if gl, use, advisory := partialGPULayersForLoadR1109(full, true, 30, true); use || advisory || gl != 0 {
		t.Fatalf("full_gpu must use its own configured path: (%d, %v, %v)", gl, use, advisory)
	}
}
