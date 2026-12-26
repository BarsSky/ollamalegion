package cppbackend

import "testing"

func TestR1115_LoadCapabilities(t *testing.T) {
	cfg := Config{EnableMoECache: true, EnableNCPUMoe: true, EnableMTP: true}
	c := LoadCapabilitiesForR1115(cfg, 128, 1)
	if !c.MoE || !c.MoECache || !c.NCPUMoe || !c.MTPModel || !c.MTPFeature || c.Mode != "on" {
		t.Fatalf("MoE capabilities = %+v", c)
	}
	if !c.MTP {
		t.Fatalf("MTP must be available for a model with a NextN layer and enabled gate: %+v", c)
	}
	if c.Reason == "" {
		t.Fatal("MTP capability must carry a reason")
	}
	noLayer := LoadCapabilitiesForR1115(cfg, 128, 0)
	if noLayer.MTP {
		t.Fatalf("model without MTP layer must not advertise MTP: %+v", noLayer)
	}
	gateOff := LoadCapabilitiesForR1115(Config{}, 128, 1)
	if gateOff.MTP {
		t.Fatalf("MTP must be off when the feature gate is off: %+v", gateOff)
	}
	dense := LoadCapabilitiesForR1115(Config{EnableMoECache: true}, 0, 0)
	if dense.MoE || dense.MoECache || dense.MTPModel || dense.MTP {
		t.Fatalf("dense model capabilities = %+v", dense)
	}
}
