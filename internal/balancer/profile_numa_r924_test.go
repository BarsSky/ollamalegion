// profile_numa_r924_test.go — R924: NUMA из профиля модели обязан доезжать
// до тела загрузки, а явный запрос — побеждать профиль.
package balancer

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestR924_ProfileNUMAReachesLoadBody(t *testing.T) {
	on := true
	prof := types.LlamaCppModelProfile{NUMA: &on}
	req := ModelOpRequest{ModelName: "m"}

	applyProfileLoadParams(&req, prof)
	if req.NUMA == nil || !*req.NUMA {
		t.Fatalf("NUMA профиля не попал в ModelOpRequest: %+v", req.NUMA)
	}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	if v, ok := body["numa"].(bool); !ok || !v {
		t.Fatalf("numa не попал в тело загрузки: %#v", body["numa"])
	}
}

func TestR924_ExplicitRequestNUMABeatsProfile(t *testing.T) {
	on := true
	off := false
	req := ModelOpRequest{ModelName: "m", NUMA: &off}

	applyProfileLoadParams(&req, types.LlamaCppModelProfile{NUMA: &on})
	if req.NUMA == nil || *req.NUMA {
		t.Fatalf("явный numa=false обязан победить профиль: %v", req.NUMA)
	}
	body := buildLlamaCppLoadBody(req, nil, nil, false)
	if v, ok := body["numa"].(bool); !ok || v {
		t.Fatalf("в тело должно уйти numa=false: %#v", body["numa"])
	}
}

func TestR924_PinnedProfileNUMAWinsManualLoad(t *testing.T) {
	on := true
	off := false
	req := ModelOpRequest{ModelName: "m", NUMA: &off}
	prof := types.LlamaCppModelProfile{NUMA: &on, Pinned: true}

	applyPinnedProfileLoadParamsR901(&req, prof)
	if req.NUMA == nil || !*req.NUMA {
		t.Fatalf("pinned-профиль обязан перебить ручной numa=false: %v", req.NUMA)
	}
}

func TestR924_ProvenanceTracksNUMA(t *testing.T) {
	on := true
	req := ModelOpRequest{ModelName: "m"}
	applyProfileLoadParams(&req, types.LlamaCppModelProfile{NUMA: &on})
	prov := trackedLoadParams(req)
	v, ok := prov["numa"]
	if !ok {
		t.Fatal("numa отсутствует в trackedLoadParams")
	}
	b, ok := v.(bool)
	if !ok || !b {
		t.Fatalf("provenance numa = %#v, want true", v)
	}
}
