package cppbackend

import "testing"

func TestR1115_LoadCapabilities(t *testing.T) {
	cfg := Config{EnableMoECache: true, EnableNCPUMoe: true, EnableMTP: true}
	c := LoadCapabilitiesForR1115(cfg, 128, 1)
	if !c.MoE || !c.MoECache || !c.NCPUMoe || !c.MTPModel || !c.MTPFeature || c.Mode != "on" {
		t.Fatalf("MoE capabilities = %+v", c)
	}
	if c.MTP {
		t.Fatalf("MTP must stay unavailable until helper exists: %+v", c)
	}
	if c.Reason == "" {
		t.Fatal("MTP unavailable must carry a reason")
	}
	dense := LoadCapabilitiesForR1115(Config{EnableMoECache: true}, 0, 0)
	if dense.MoE || dense.MoECache || dense.MTPModel || dense.MTP {
		t.Fatalf("dense model capabilities = %+v", dense)
	}
}
