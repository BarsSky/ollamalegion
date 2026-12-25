// reasoning_budget.go — R783 (2026-11-27): бюджет ответа при ВКЛЮЧЁННЫХ
// размышлениях.
//
// ЖИВОЙ ВОПРОС ВЛАДЕЛЬЦА: «если включён флаг reasoning специально — как быть,
// чтобы не вырабатывался бюджет клиента?».
//
// ЧТО ПРОИСХОДИТ ФИЗИЧЕСКИ. Размышления — это токены того же бюджета
// (`num_predict`/`max_tokens`), что и видимый ответ. Модель пишет их ПЕРВЫМИ.
// Если клиент дал 400 токенов, а модель думает 600 — видимого ответа не
// останется вовсе, и клиент получит `done_reason=length` с пустым content.
// Живой замер на стенде (Qwen3.8-9B-Distill Q4_K_M, 8 ГБ, окно 8192):
// `think:true`, `num_predict=400` → `thinking_len=1752`, `content_len=0`.
//
// ДВЕ ЗАЩИТЫ, ОБЕ НАСТРАИВАЕМЫЕ.
//
//  1. Минимальный бюджет под размышления (этот файл, raiseBudgetForReasoningR783).
//     Если размышления включены и клиент задал бюджет МЕНЬШЕ
//     CPPWORKER_REASONING_MIN_N_PREDICT (по умолчанию 1024) — бюджет поднимается
//     до этого минимума (сверху ограничен CPPWORKER_MAX_N_PREDICT и подгонкой
//     под окно модели). Это не «щедрость»: при 400 токенах модель физически не
//     успевает и подумать, и ответить, то есть клиент получает не короткий
//     ответ, а НИЧЕГО. Бюджет только повышается — клиентский запрос большего
//     размера не уменьшается никогда.
//
//  2. Аварийный повтор без размышлений (reasoningAteAnswerR783 +
//     pairs в путях генерации). Если ход всё равно закончился «только
//     размышлениями» (модель думала дольше, чем позволяет бюджет), воркер один
//     раз повторяет генерацию промптом с `enable_thinking=false`. Клиент получает
//     ответ вместо пустоты. Выключатель:
//     CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING=0.
//     На tools-пути этот повтор был и раньше (R406, со своим более строгим
//     предикатом по токенам бюджета) — здесь он добавлен путям, где его не было:
//     обычный /api/chat без tools и /v1/chat/completions без tools.
//
// ПОЧЕМУ НЕ «ПРОСТО УВЕЛИЧИТЬ ВСЕМ». Бюджет — не наша собственность: клиент
// (Cline/DSH/OpenWebUI) по нему планирует контекст, стоимость и обрыв хода.
// Поэтому повышение ограничено минимумом, а не «сколько захочется», и никогда не
// уменьшает клиентское значение.
package main

import (
	"os"
	"strconv"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

// defaultReasoningMinNPredictR783 — минимум токенов, при котором размышления
// вообще имеют смысл: модель успевает подумать и сказать видимый ответ.
//
// 1024 выбрано по замеру: на коротком вопросе Qwen3.8-9B тратит ~600–1000
// токенов размышлений (1752 токена — на длинном), плюс 100–300 на ответ.
// Меньше — гарантированный пустой ответ при reasoning ON.
const defaultReasoningMinNPredictR783 = 1024

// reasoningMinNPredictR783 — значение CPPWORKER_REASONING_MIN_N_PREDICT.
//
// Пусто → умолчание (1024). 0 или отрицательное → защита ВЫКЛЮЧЕНА (клиентский
// бюджет уважается дословно). Мусор → умолчание: «непонятное значение» не
// должно ни ломать запросы, ни незаметно выключать защиту.
func reasoningMinNPredictR783() int {
	if currentConfig != nil && currentConfig.ReasoningMinNPredict != nil {
		if n := *currentConfig.ReasoningMinNPredict; n > 0 {
			return n
		}
		return 0
	}
	raw := strings.TrimSpace(os.Getenv("CPPWORKER_REASONING_MIN_N_PREDICT"))
	if raw == "" {
		return defaultReasoningMinNPredictR783
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return defaultReasoningMinNPredictR783
	}
	if n <= 0 {
		return 0
	}
	return n
}

// reasoningFallbackWithoutThinkingR783 — разрешён ли аварийный повтор без
// размышлений (CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING, по умолчанию 1).
//
// Почему по умолчанию включён: альтернатива — пустой ответ. Клиент, который
// явно просил размышления, получает не «то же самое, но без размышлений» по
// своей воле, а единственный возможный содержательный ответ; факт повтора виден
// в логе и в диагностике.
func reasoningFallbackWithoutThinkingR783() bool {
	if currentConfig != nil && currentConfig.ReasoningFallbackWithoutThinking != nil {
		return *currentConfig.ReasoningFallbackWithoutThinking
	}
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING")))
	switch raw {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// raiseBudgetForReasoningR783 — поднять бюджет до минимума под размышления.
//
// Возвращает (бюджет, поднят ли). Поднимает ТОЛЬКО когда размышления включены и
// клиентское значение МЕНЬШЕ минимума. nPredict <= 0 значит «клиент длину не
// задавал» — такой бюджет уже приходит из дефолтов модели (R463: 8192 для
// reasoning-моделей), трогать его здесь нечем.
func raiseBudgetForReasoningR783(nPredict int, reasoningEnabled bool) (int, bool) {
	if !reasoningEnabled || nPredict <= 0 {
		return nPredict, false
	}
	want := reasoningMinNPredictR783()
	if want <= 0 || nPredict >= want {
		return nPredict, false
	}
	if ceiling := maxNPredictCeilingR463(); ceiling > 0 && want > ceiling {
		want = ceiling
	}
	if want <= nPredict {
		return nPredict, false
	}
	return want, true
}

// logReasoningBudgetRaisedR783 — след поднятия бюджета в логе и диагностике.
//
// Без этой строки «почему модель написала больше, чем я просил» неотличимо от
// дефекта: клиент видит в usage токены сверх max_tokens и не знает причины.
func logReasoningBudgetRaisedR783(surface, modelName string, from, to int) {
	logger.Get().Infow("reasoning budget raised to keep the visible answer (R783)",
		"surface", surface,
		"model", modelName,
		"client_n_predict", from,
		"effective_n_predict", to,
		"min_n_predict", reasoningMinNPredictR783(),
		"reason", "reasoning shares the same num_predict budget and is generated first")
}

// reasoningAteAnswerR783 — ход закончился «только размышлениями»: видимого
// ответа нет, а размышления были.
//
// ПОЧЕМУ НУЖЕН ПРОМПТ, А НЕ ТОЛЬКО ВЫВОД. Шаблон qwen3.5 (и другие «thinking-
// by-default») сам открывает блок размышлений В КОНЦЕ ПРОМПТА. В таком случае в
// выводе модели НЕТ маркеров `<think>` вовсе: модель продолжает уже открытый
// блок, и весь сырой текст — размышления. Парный разбор по тегам такой случай не
// видит (hasReasoning=false) — именно на этом сорвалась первая версия защиты:
// бюджет поднялся до 1024, модель выдала 3284 символа размышлений, а повтор не
// сработал, и клиент получил синтетическое пояснение вместо ответа.
// Поэтому разбор — SplitReasoningContentFromPrompt, который учитывает, чем
// закончился промпт (R216/R493).
func reasoningAteAnswerR783(prompt, fullOutput string) bool {
	if strings.TrimSpace(fullOutput) == "" {
		return false
	}
	var reasoning, content string
	var hasReasoning bool
	if strings.TrimSpace(prompt) != "" {
		reasoning, content, hasReasoning = SplitReasoningContentFromPrompt(prompt, fullOutput)
	} else {
		reasoning, content, hasReasoning = SplitReasoningContent(fullOutput)
	}
	if !hasReasoning || strings.TrimSpace(reasoning) == "" {
		return false
	}
	return strings.TrimSpace(cleanFinalContent(content)) == ""
}

// shouldRetryWithoutThinkingR783 — итоговое решение об аварийном повторе.
//
// Условия собраны в одной функции, чтобы пути (/api/chat стрим, /v1 стрим)
// не расходились: повтор разрешён, когда он разрешён вообще (выключатель),
// у нас есть готовый промпт без размышлений, и текущий ход действительно съел
// бюджет на размышления.
func shouldRetryWithoutThinkingR783(reasoningEnabled bool, prompt, fullOutput, noThinkingPrompt string) bool {
	if !reasoningEnabled || strings.TrimSpace(noThinkingPrompt) == "" {
		return false
	}
	if !reasoningFallbackWithoutThinkingR783() {
		return false
	}
	return reasoningAteAnswerR783(prompt, fullOutput)
}

// noThinkingPromptForRetryR783 — промпт без размышлений для аварийного повтора
// (пусто, если размышления выключены или шаблон такой путь не поддержал).
//
// Строится тем же native-путём с enable_thinking=false, что R406/R777: LEGACY-
// путь оставил бы размышления включёнными по умолчанию шаблона, и повтор ушёл бы
// в те же размышления.
func noThinkingPromptForRetryR783(modelName string, msgs []chatMessage, opts chatPromptOptions) string {
	if !requestReasoningMode(modelName, opts) {
		return ""
	}
	return buildChatPromptNoThinkingR406(msgs, modelName)
}
