package balancer

import (
	"testing"
	"time"
)

func TestR900_SplitGGUFSizeUsesAllShards(t *testing.T) {
	mc := newModelCatalog()
	mc.storeEntries("a10", []catalogModelMeta{
		{
			Name:              "Qwen4-35B-A3B-UD-Q4_K_M",
			SizeBytes:         23 * 1024 * 1024 * 1024,
			SplitParts:        2,
			SplitPartsPresent: 1,
			SplitComplete:     false,
		},
		{
			Name:              "Qwen4-35B-A3B-UD-Q4_K_M",
			SizeBytes:         35 * 1024 * 1024 * 1024,
			SplitParts:        2,
			SplitPartsPresent: 2,
			SplitComplete:     true,
		},
	}, "", time.Now())
	size, ok := mc.sizeForModel("Qwen4-35B-A3B-UD-Q4_K_M")
	if !ok {
		t.Fatal("размер полной split-модели не найден")
	}
	if size != 35*1024*1024*1024 {
		t.Fatalf("size=%d, want total sum 35 GiB (не первый shard)", size)
	}
	if !mc.splitCompleteForModel("Qwen4-35B-A3B-UD-Q4_K_M") {
		t.Fatal("полный split ошибочно считается неполным")
	}
	if parts, present, complete := mc.splitInfoForModel("Qwen4-35B-A3B-UD-Q4_K_M"); parts != 2 || present != 2 || !complete {
		t.Fatalf("splitInfo=(%d,%d,%v), want (2,2,true)", parts, present, complete)
	}
}

func TestR900_IncompleteSplitIsNotLoadable(t *testing.T) {
	mc := newModelCatalog()
	mc.storeEntries("a10", []catalogModelMeta{{
		Name:              "broken",
		SizeBytes:         23 * 1024 * 1024 * 1024,
		SplitParts:        2,
		SplitPartsPresent: 1,
		SplitComplete:     false,
	}}, "", time.Now())
	if _, ok := mc.sizeForModel("broken"); !ok {
		t.Fatal("размер неполного split должен быть известен для честного отказа")
	}
	if mc.splitCompleteForModel("broken") {
		t.Fatal("неполный split нельзя считать полным")
	}
	if parts, present, complete := mc.splitInfoForModel("broken"); parts != 2 || present != 1 || complete {
		t.Fatalf("splitInfo=(%d,%d,%v), want (2,1,false)", parts, present, complete)
	}
}

func TestR900_GetModelSizeUsesCatalog(t *testing.T) {
	p := &Proxy{modelCatalog: newModelCatalog()}
	p.modelCatalog.storeEntries("a10", []catalogModelMeta{{
		Name:              "Qwen4",
		SizeBytes:         35 * 1024 * 1024 * 1024,
		SplitParts:        2,
		SplitPartsPresent: 2,
		SplitComplete:     true,
	}}, "", time.Now())
	if got := p.getModelSizeBytes("Qwen4"); got != 35*1024*1024*1024 {
		t.Fatalf("getModelSizeBytes=%d, want 35 GiB", got)
	}
}
