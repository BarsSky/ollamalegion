package main

// model_caps_r879.go — R879 (2026-12-11): возможности модели как ФАКТ, а не дефолт.
//
// ЗАЧЕМ. По решению владельца жёсткие ограничения планирования — это возможности
// модели (max context, reasoning, tools, vision, kv-слои, chat-template), а
// env-дефолты — только fallback при отсутствии явного intent. Для карточки
// «GGUF models → Модели на диске» те же факты теперь публикуются в
// /api/models/files (handlers_model_dir.go: capabilities).

import "strings"

// archInReasoningListR879 — поддерживает ли модель размышления по архитектуре.
//
// Источник — тот же список префиксов, что у reasoning-routing воркера
// (getReasoningArchList): UI и решение не расходятся.
func archInReasoningListR879(arch string) bool {
	a := strings.ToLower(strings.TrimSpace(arch))
	if a == "" {
		return false
	}
	for _, p := range getReasoningArchList() {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" && strings.Contains(a, p) {
			return true
		}
	}
	return false
}
