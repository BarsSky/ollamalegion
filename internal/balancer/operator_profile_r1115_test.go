package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR1115_OperatorLoadProfileAndPinned(t *testing.T) {
	mib := 256
	n := 2
	prof := types.LlamaCppModelProfile{
		OperatorLoad: &types.OperatorLoadOptions{MoECacheMib: &mib, NCPUMoe: &n},
		Pinned:       true,
	}
	req := ModelOpRequest{ModelName: "m"}
	applyProfileLoadParams(&req, prof)
	if req.OperatorLoad == nil || req.OperatorLoad.MoECacheMib == nil || *req.OperatorLoad.MoECacheMib != 256 {
		t.Fatalf("applyProfileLoadParams lost operatorLoad: %+v", req.OperatorLoad)
	}
	manual := ModelOpRequest{ModelName: "m"}
	applyPinnedProfileLoadParamsR901(&manual, prof)
	if manual.OperatorLoad == nil || manual.OperatorLoad.NCPUMoe == nil || *manual.OperatorLoad.NCPUMoe != 2 {
		t.Fatalf("pinned profile lost operatorLoad: %+v", manual.OperatorLoad)
	}
}

// R1139: auto-load строит запрос без operatorLoad; поля приходят из профиля
// через общий applyProfileLoadParams. Проверяем именно этот путь, иначе
// MoE/MTP-настройки молча терялись бы в клиентской автозагрузке.
func TestR1139_AutoLoadProfileKeepsOperatorLoad(t *testing.T) {
	mib := 512
	n := 23
	prof := types.LlamaCppModelProfile{
		OperatorLoad: &types.OperatorLoadOptions{MoECacheMib: &mib, NCPUMoe: &n},
	}
	req := buildAutoLoadRequest("m", nil, nil, nil)
	req.LoadOrigin = LoadOriginRequest
	if req.OperatorLoad != nil {
		t.Fatalf("auto-load request unexpectedly built operatorLoad: %+v", req.OperatorLoad)
	}
	applyProfileLoadParams(&req, prof)
	if req.OperatorLoad == nil || req.OperatorLoad.MoECacheMib == nil || *req.OperatorLoad.MoECacheMib != 512 ||
		req.OperatorLoad.NCPUMoe == nil || *req.OperatorLoad.NCPUMoe != 23 {
		t.Fatalf("auto-load lost profile operatorLoad: %+v", req.OperatorLoad)
	}
}
