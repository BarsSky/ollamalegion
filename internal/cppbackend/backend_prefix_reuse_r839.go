// backend_prefix_reuse_r839.go — R839 (2026-12-03): наблюдаемый признак
// «умеет ли эта модель переиспользовать префикс-KV».
//
// ПОЧЕМУ НЕ СТАТИЧЕСКОЕ СВОЙСТВО. Гибридная память (qwen35: attention +
// recurrent) не поддерживает частичный откат KV, но узнать это можно только
// ПРИ ПОПЫТКЕ: мост в pc_prepare зовёт llama_memory_seq_rm и запоминает
// результат. Отсюда семантика «уже наблюдали», а не «модель такая-то»:
//
//	(true, true)  — переиспользование уже удавалось (частичный откат или
//	                полный снимок состояния R860);
//	(false, true) — откат уже не удавался (гибридная память);
//	(false, false) — наблюдений нет (модель только загружена).
//
// Зачем воркеру: CPPWORKER_HISTORY_COMPACT=auto включает сжатие истории только
// там, где переиспользования НЕТ. На модели с обычной attention сжатие меняет
// старую часть промпта и заставляет пересчитывать префикс — то есть вредит.
package cppbackend

import "ollama-loadbalancer/c/bridge"

// PrefixReuseStatus — статус переиспользования префикса для загруженной модели.
func (b *Backend) PrefixReuseStatus(modelName string) (supported bool, known bool) {
	if b == nil || modelName == "" {
		return false, false
	}
	handle, ok := b.GetHandle(modelName)
	if !ok || handle == nil {
		return false, false
	}
	return bridge.PrefixReuseStatus(handle)
}

// PrefixStateStats — R860: счётчики полного снимка состояния (гибридная
// память). Не зависит от имени модели: мост один на процесс.
func (b *Backend) PrefixStateStats() bridge.PrefixStateCounters {
	return bridge.PrefixStateStats()
}
