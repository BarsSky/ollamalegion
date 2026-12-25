package main

// model_caps.go — R879 (2026-12-11): возможности модели как ФАКТ, а не дефолт.
//
// ЗАЧЕМ. По решению владельца жёсткие ограничения планирования — это возможности
// модели (max context, reasoning, tools, vision, kv-слои, chat-template), а
// env-дефолты — только fallback при отсутствии явного intent. Для карточки
// «GGUF models → Модели на диске» те же факты теперь публикуются в
// /api/models/files (handlers_model_dir.go: capabilities).

// archInReasoningListR879 — поддерживает ли модель размышления по архитектуре.
//
// R1124: единый источник — IsReasoningModel (семейство + legacy-фолбэк), а не
// отдельный env-расширяемый список. UI и решение не расходятся.
func archInReasoningListR879(arch string) bool {
	return IsReasoningModel(arch)
}
