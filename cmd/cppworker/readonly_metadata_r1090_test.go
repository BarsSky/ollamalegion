package main

import (
	"encoding/json"
	"testing"
)

// TestD_L1_5_ExplicitReadOnlyHint — D-L1-5: explicit tool metadata is
// authoritative; a name-list entry is only a fallback for clients that do not
// send capability metadata.
func TestD_L1_5_ExplicitReadOnlyHint(t *testing.T) {
	var req chatRequest
	raw := `{"model":"m","messages":[],"tools":[
		{"type":"function","function":{"name":"custom_list","description":"list things","parameters":{"type":"object"}},
		 "annotations":{"readOnlyHint":true}},
		{"type":"function","function":{"name":"read_files","description":"read","parameters":{"type":"object"}},
		 "readOnlyHint":false}
	]}`
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("metadata decode: %v", err)
	}
	hints := readOnlyHintsR1090(req.Tools)
	if v, ok := hints["custom_list"]; !ok || !v {
		t.Fatalf("custom_list hint = (%v,%v), want (true,true)", v, ok)
	}
	if v, ok := hints["read_files"]; !ok || v {
		t.Fatalf("read_files explicit false = (%v,%v), want (false,true)", v, ok)
	}
	if !isReadOnlyToolR1090("custom_list", hints) {
		t.Fatal("explicit readOnlyHint=true must win")
	}
	if isReadOnlyToolR1090("read_files", hints) {
		t.Fatal("explicit readOnlyHint=false must override the name fallback")
	}
	if !isReadOnlyToolR1090("read_files", nil) {
		t.Fatal("missing metadata must keep the read-only name fallback")
	}
}

func TestD_L1_5_CustomReadToolCycleNeedsMetadata(t *testing.T) {
	a := loopPairMsgsR898("custom_list", `{"page":1}`, `[{"result":"A"}]`)
	b := loopPairMsgsR898("custom_list", `{"page":2}`, `[{"result":"B"}]`)
	msgs := loopHistoryR898(a, b, a, b)
	if d := detectLoopR898(msgs); d.Trip {
		t.Fatalf("custom name without metadata must stay conservative: %+v", d)
	}
	hints := map[string]bool{"custom_list": true}
	d := detectLoopR898(msgs, hints)
	if !d.Trip || d.Reason != "read_only_cycle" {
		t.Fatalf("explicit read-only cycle did not trip: %+v", d)
	}
	// Explicit false on a known read-only name disables the name fallback.
	ra := loopPairMsgsR898("read_files", `{"files":["a"]}`, `[{"result":"A"}]`)
	rb := loopPairMsgsR898("read_files", `{"files":["b"]}`, `[{"result":"B"}]`)
	readMsgs := loopHistoryR898(ra, rb, ra, rb)
	if d := detectLoopR898(readMsgs, map[string]bool{"read_files": false}); d.Trip {
		t.Fatalf("explicit false must override name fallback: %+v", d)
	}
}
