package cppbackend

import "ollama-loadbalancer/internal/memfit"

// R1144: nCpuMoe переносит экспертов первых N физических блоков на CPU.
// Memfit должен видеть эту часть весов как CPU-only, иначе он считает её
// кандидатом на VRAM/RPC и раскладка становится хуже фактической.
//
// Оценка согласована с operator advisor R1141: доля экспертов — остаток от
// trunk-доли; для MoE-моделей >=20 GiB применяется A3B-class 0.10, иначе 0.30.
// Это именно оценка: если FFNPerLayer отсутствует, все блоки считаются MoE.
func hostExpertBytesForNCpuMoeR1144(meta *GGUFModelMeta, nCpuMoe int) memfit.Bytes {
	if meta == nil || meta.ExpertCount <= 0 || meta.NLayers <= 0 || meta.SizeBytes <= 0 || nCpuMoe <= 0 {
		return 0
	}
	if nCpuMoe > meta.NLayers {
		nCpuMoe = meta.NLayers
	}
	trunkFrac := 0.30
	if meta.SizeBytes >= 20*1024*1024*1024 {
		trunkFrac = 0.10
	}
	expertBytes := int64(float64(meta.SizeBytes) * (1.0 - trunkFrac))
	if expertBytes <= 0 {
		return 0
	}
	moeBlocks, hostBlocks := 0, 0
	for i := 0; i < meta.NLayers; i++ {
		isMoE := true
		if len(meta.FFNPerLayer) >= meta.NLayers {
			isMoE = meta.FFNPerLayer[i] > 0
		}
		if !isMoE {
			continue
		}
		moeBlocks++
		if i < nCpuMoe {
			hostBlocks++
		}
	}
	if moeBlocks == 0 || hostBlocks == 0 {
		return 0
	}
	return memfit.Bytes(expertBytes * int64(hostBlocks) / int64(moeBlocks))
}
