// turn_guard_r832.go — R832 (2026-12-03): подсказка на ход, который может
// закончиться «пустым продолжением» без вызова инструмента.
//
// ЖИВОЙ ДЕФЕКТ (Cline → Qwen3.8-9B, стенд 2026-12-03, без размышлений).
// После успешного вызова `editor` модель дважды подряд (msg 16 и msg 20 дампа)
// ответила заголовком и завершила ход:
//
//	Теперь создаю основную логику веб-панели управления:
//
//	# Создание веб-панели управления Docker Registry
//
// tool_calls=0, done_reason=stop. Для Cline это «задача завершена»:
// «Response without tool calls will considered as completed with final
// answer» — задача закрылась, хотя ни одного файла логики нет. Пользователь
// нажал «продолжи» — модель повторила ТОТ ЖЕ по смыслу ход (temperature=0),
// и так по кругу.
//
// ПОЧЕМУ РЕМОНТ НЕ СРАБОТАЛ. В `writeChatStreamResponseWithTools` повтор
// разрешён только при `anyStreamed == false`; на no-thinking пути первая же
// проза сразу уходит клиенту, и в логе видно
// «retry skipped — stream already started (R404)». С включёнными
// размышлениями первые токены — `thinking`, content ещё не отправлен, и окно
// для повтора есть. То есть дыра именно в no-thinking режиме.
//
// ЧТО ДЕЛАЕМ. Repair постфактум невозможен (ответ уже у клиента — второй
// дублировал бы контент), поэтому подсказка упреждающая: если клиент просит
// ПРОДОЛЖИТЬ, инструменты есть, а предыдущий ход ассистента закончился без
// вызова — в system добавляется одна короткая инструкция. Это тот же механизм,
// что R455/R457 (детерминированный, без модели), и он не меняет протокол.
//
// РУБИЛЬНИК: CPPWORKER_TURN_GUARD=off (0/false/no) — подсказка выключена.
package main

import (
	"os"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

// turnGuardHintR832 — текст подсказки. Без внутренних номеров правок: они
// остаются в коде/логах (см. R832 в client_tool_guidance.go).
const turnGuardHintR832 = "Предыдущий ход завершился без вызова инструмента, хотя задача не завершена. " +
	"Продолжай выполнение вызовом инструмента: ответ без вызова клиент считает финальным ответом " +
	"и закрывает задачу, даже если работа не сделана."

// turnGuardMaxNudgeR832 — «продолжи» — короткая реплика; длинный текст с
// задачей подсказки не требует (это новый запрос, а не продолжение).
const turnGuardMaxNudgeR832 = 64

// turnGuardEnabledR832 — включена ли подсказка.
func turnGuardEnabledR832() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CPPWORKER_TURN_GUARD"))) {
	case "off", "0", "false", "no", "disabled":
		return false
	}
	return true
}

// turnGuardHintForR832 — подсказка или "" (условия см. в шапке файла).
func turnGuardHintForR832(msgs []chatMessage, hasTools bool) string {
	if !hasTools || !turnGuardEnabledR832() || len(msgs) == 0 {
		return ""
	}
	last := msgs[len(msgs)-1]
	if !strings.EqualFold(last.Role, "user") || !isContinuationNudgeR832(last.Content) {
		return ""
	}
	// Предыдущий ход ассистента: без вызова — задача не двигалась.
	for i := len(msgs) - 1; i >= 0; i-- {
		if !strings.EqualFold(msgs[i].Role, "assistant") {
			continue
		}
		if len(msgs[i].ToolCalls) == 0 {
			return turnGuardHintR832
		}
		return ""
	}
	return ""
}

// isContinuationNudgeR832 — короткая просьба продолжить («продолжи»,
// «continue», «дальше»…). Вопрос («продолжить?») не считается: это уточнение
// к оператору, а не команда продолжать.
func isContinuationNudgeR832(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" || len([]rune(t)) > turnGuardMaxNudgeR832 || strings.Contains(t, "?") {
		return false
	}
	stems := []string{"продолж", "дальше", "continue", "go on", "keep going", "давай дальше"}
	for _, stem := range stems {
		if strings.Contains(t, stem) {
			return true
		}
	}
	return false
}

// injectTurnGuardHintR832 — добавить подсказку в system и вернуть новые
// сообщения. Вынесено отдельно, чтобы вызов в сборке промпта был виден тесту.
func injectTurnGuardHintR832(msgs []chatMessage, system, modelName string, hasTools bool) ([]chatMessage, string) {
	hint := turnGuardHintForR832(msgs, hasTools)
	if hint == "" {
		return msgs, system
	}
	next := strings.TrimSpace(system + "\n\n" + hint)
	logger.Get().Infow("turn guard hint injected (R832)",
		"model", modelName, "hint_len", len(hint), "has_tools", hasTools)
	return upsertSystemMessage(msgs, next), next
}
