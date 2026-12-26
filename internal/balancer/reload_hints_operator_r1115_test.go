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

// R1140: профиль с operatorLoad и adaptive strategy не должны одновременно
// отправлять nCpuMoe и legacy overrideTensors — worker валидатор отвергнет
// такой конфликт. Без operatorLoad старое поведение (override из стратегии)
// сохраняется.
func TestR1140_OperatorLoadDoesNotMixWithAdaptiveOverrides(t *testing.T) {
	n := 23
	payload := map[string]interface{}{
		"operatorLoad": &types.OperatorLoadOptions{NCPUMoe: &n},
	}
	strategy := &AdaptiveStrategy{
		OverrideTensors:     []string{`blk\.\d+\.ffn_.*_exps\.weight`},
		OverrideTensorBufts: []string{"CPU"},
	}
	out := enrichReloadPayload(payload, strategy)
	if _, ok := out["overrideTensors"]; ok {
		t.Fatalf("operatorLoad + adaptive overrideTensors must not be sent together: %+v", out)
	}
	legacy := map[string]interface{}{}
	outLegacy := enrichReloadPayload(legacy, strategy)
	if _, ok := outLegacy["overrideTensors"]; !ok {
		t.Fatalf("legacy adaptive overrideTensors must stay for models without operatorLoad: %+v", outLegacy)
	}
}
