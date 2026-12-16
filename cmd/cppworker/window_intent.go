package main

// window_intent_r881.go — R881 (2026-12-11): окно загрузки выбирается из INTENT.
//
// Политика владельца: env-дефолты (CPPWORKER_CTX_SIZE и т.п.) — только fallback,
// когда явного намерения нет вовсе. Порядок:
//
//	запрос клиента  >  профиль модели (интент оператора / preset страницы)  >  env
//
// Функция чистая: её результат уходит в план gpu_layers/tensor_split, поэтому
// «план для 8192, а грузим 32768» (живой дефект) больше не воспроизводится.
// Источник возвращается для лога/провенанса: request|profile|env_default.

// resolveLoadWindowIntentR881 — окно и его источник.
//
// requestCtx = 0 означает «клиент не задавал окно» (не «окно 0»).
func resolveLoadWindowIntentR881(requestCtx, profileCtx, envDefault int) (window int, source string) {
	if requestCtx > 0 {
		return requestCtx, "request"
	}
	if profileCtx > 0 {
		return profileCtx, "profile"
	}
	return envDefault, "env_default"
}
