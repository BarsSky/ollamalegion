package types

import "testing"

func TestOperatorLoadOptions_ValidateAndClone(t *testing.T) {
	zero := 0
	one := 1
	share := 0.5
	op := &OperatorLoadOptions{MoECacheMib: &one, MoECacheCPUShare: &share, NCPUMoe: &zero, MTP: boolPtr(true)}
	if err := op.Validate(); err != nil {
		t.Fatalf("valid operator load: %v", err)
	}
	clone := op.Clone()
	*clone.MoECacheMib = 2
	if *op.MoECacheMib != 1 {
		t.Fatal("Clone must deep-copy pointer fields")
	}
	badShare := &OperatorLoadOptions{MoECacheCPUShare: &share}
	if err := badShare.Validate(); err == nil {
		t.Fatal("share without cache must be rejected")
	}
	badShare2 := &OperatorLoadOptions{MoECacheMib: &one, MoECacheCPUShare: floatPtr(2)}
	if err := badShare2.Validate(); err == nil {
		t.Fatal("share >1 must be rejected")
	}
	badNCpu := &OperatorLoadOptions{NCPUMoe: intPtr(-1)}
	if err := badNCpu.Validate(); err == nil {
		t.Fatal("negative nCpuMoe must be rejected")
	}
	if MergeOperatorLoad(op, &OperatorLoadOptions{NCPUMoe: &one}) == nil {
		t.Fatal("MergeOperatorLoad must preserve fields")
	}
}

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }

func TestLlamaAdvancedRejectsTargetCtxTypeMTP(t *testing.T) {
	mtp := "mtp"
	if err := (&LlamaAdvanced{CtxType: &mtp}).Validate(); err == nil {
		t.Fatal("ctx_type=mtp on target must be rejected")
	}
	def := "default"
	if err := (&LlamaAdvanced{CtxType: &def}).Validate(); err != nil {
		t.Fatalf("ctx_type=default should remain valid: %v", err)
	}
}
