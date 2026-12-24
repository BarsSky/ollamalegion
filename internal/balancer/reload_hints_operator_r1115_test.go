package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1115_ReloadHintsCarryOperatorLoad(t *testing.T) {
	mib := 256
	n := 2
	op := &types.OperatorLoadOptions{MoECacheMib: &mib, NCPUMoe: &n}
	h := ReloadHints{OperatorLoad: op}
	body := asyncReloadLoadBody("m", 32768, h)
	if body["operatorLoad"] == nil {
		t.Fatalf("async reload body lost operatorLoad: %+v", body)
	}
	payload := map[string]interface{}{}
	applyReloadHintsToPayload(payload, h)
	if payload["operatorLoad"] == nil {
		t.Fatalf("reload payload lost operatorLoad: %+v", payload)
	}
}
