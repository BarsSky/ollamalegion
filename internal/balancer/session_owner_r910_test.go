//go:build llama_stub

package balancer

import "testing"

// TestR910_SessionSnapshotsExposeModelOwner — API/UI должны видеть, какой чат
// владеет загруженной копией backend+model, и отличать его от других чатов на
// той же копии. Само владение при этом не меняется.
func TestR910_SessionSnapshotsExposeModelOwner(t *testing.T) {
	p := &Proxy{sessionMgr: NewSessionManager()}
	t.Cleanup(p.sessionMgr.Stop)
	p.sessionMgr.Set("s-owner", "b1", "m", "client", "127.0.0.1", "ua")
	p.sessionMgr.Set("s-guest", "b1", "m", "client", "127.0.0.1", "ua")
	p.sessionMgr.SetChatIdentity("s-owner", ChatIdentityR910{
		ID: "chat-owner", Key: "chat:owner", Source: "test",
	})
	p.sessionMgr.SetChatIdentity("s-guest", ChatIdentityR910{
		ID: "chat-guest", Key: "chat:guest", Source: "test",
	})
	p.claimModelOwnershipR910("b1", "m", ChatIdentityR910{
		ID: "chat-owner", Key: "chat:owner", Source: "test",
	})

	snaps := p.GetSessionSnapshotsR910()
	if len(snaps) != 2 {
		t.Fatalf("snapshots = %d, want 2", len(snaps))
	}
	seenOwner, seenGuest := false, false
	for _, s := range snaps {
		switch s.ID {
		case "s-owner":
			seenOwner = true
			if s.ModelOwnerChatID != "chat-owner" || s.ModelOwnerChatKey != "chat:owner" {
				t.Fatalf("owner fields = %+v", s)
			}
			if !s.IsModelOwner {
				t.Fatal("owner chat snapshot has isModelOwner=false")
			}
			if s.ModelOwnerLeaseUntil == nil || s.ModelOwnerLeaseUntil.IsZero() {
				t.Fatal("owner snapshot has no leaseUntil")
			}
		case "s-guest":
			seenGuest = true
			if s.ModelOwnerChatID != "chat-owner" {
				t.Fatalf("guest must still see the copy owner, got %+v", s)
			}
			if s.IsModelOwner {
				t.Fatal("guest chat snapshot marked as model owner")
			}
		}
	}
	if !seenOwner || !seenGuest {
		t.Fatalf("missing snapshots: owner=%v guest=%v", seenOwner, seenGuest)
	}
}
