package cppbackend

import "testing"

func TestR1144_HostExpertBytesForNCpuMoe(t *testing.T) {
	meta := &GGUFModelMeta{
		SizeBytes:   8 << 30, // <20 GiB → generic MoE ratio 0.30
		NLayers:     4,
		ExpertCount: 8,
		FFNPerLayer: []int{0, 100, 0, 100},
	}
	if got := hostExpertBytesForNCpuMoeR1144(meta, 0); got != 0 {
		t.Fatalf("nCpuMoe=0: got %d, want 0", got)
	}
	// 0.70 * 8 GiB = 5.6 GiB expert bytes, 2 MoE blocks; n=2 covers block 1.
	if got, want := int64(hostExpertBytesForNCpuMoeR1144(meta, 2)), int64(8<<30)*7/10/2; got != want {
		t.Fatalf("nCpuMoe=2: got %d, want %d", got, want)
	}
	if got, want := int64(hostExpertBytesForNCpuMoeR1144(meta, 4)), int64(8<<30)*7/10; got != want {
		t.Fatalf("nCpuMoe=4: got %d, want %d", got, want)
	}
	if got := hostExpertBytesForNCpuMoeR1144(&GGUFModelMeta{SizeBytes: 8 << 30, NLayers: 4, ExpertCount: 0}, 4); got != 0 {
		t.Fatalf("dense model: got %d, want 0", got)
	}
}
