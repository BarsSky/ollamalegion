// tool_loop_guard.go — R776 (2026-11-26): предохранитель цикла инструментов.
//
// ЗАЧЕМ. Живая жалоба: «зацикливание и повторение». Диагностика 2026-11-26
// показала два разных явления, и это — про первое из них, независимое от клиента:
// модель может подряд вызвать ОДИН И ТОТ ЖЕ инструмент с ОДНИМИ И ТЕМИ ЖЕ
// аргументами (read_files того же файла, run_commands той же команды), получать
// тот же результат и вызывать снова. Клиент сохраняет каждый шаг в историю,
// контекст растёт, ход не кончается. Существующие механизмы (tool_guard R496,
// reload-loop limit, context guard R765) считают «слабые ходы» и повторы ЗАПРОСОВ,
// но не одинаковые ВЫЗОВЫ ИНСТРУМЕНТОВ.
//
// ПРАВИЛО. Запоминаем подпись последних вызовов (модель + явный session key +
// имя инструмента + sha256 аргументов). Если одна и та же подпись встретилась
// LIMIT раз подряд (по умолчанию 3), эти LIMIT вызовов отдаются клиенту;
// СЛЕДУЮЩИЙ такой вызов не отдаётся: вместо него воркер возвращает обычный
// текст с объяснением, что дальнейшие повторы остановлены.
//
// R1064: state keyed by (model, X-Session-ID) with model-only fallback for
// direct worker calls. If the last two history observations for the same call
// signature have different results, it is polling, not a loop: deliver the call
// and reset the delivery counter for that signature. R898/R890 remain the
// history/cycle layer; R776 is the generation-time delivery guard.
//
// НАСТРОЙКА. CPPWORKER_TOOL_LOOP_LIMIT: 3 (default), 0 — выключить, иное — предел.
// Мусор и отрицательное значение дают 3 (опечатка не должна ослаблять защиту).
//
// ПОЧЕМУ НЕ РВЁМ СТРИМ. Отдаём обычный текстовый ответ, а не ошибку: для клиента
// это ответ модели, он не уходит в recovery-цикл, а пользователь видит причину.
//
// R883 (2026-12-12): текст уходит CONTENT-ДЕЛЬТОЙ, а финальный кадр остаётся
// пустым (tool_calls нет; done_reason — stop либо length по R320/R394). Раньше
// пояснение подставлялось в content финального кадра уже после того, как проза
// ушла дельтами: Cline получал два разных текста одного хода и падал на
// «text part … not found». Смешивать каналы нельзя — либо валидный вызов, либо
// текст; объяснение — всегда текст. Диагностика — в лог (tool_loop_breaker=true
// и поля) и в кольцо сбоев.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	toolLoopLimitDefaultR776 = 3
	// Короче TTL и «свежесть» записи: протухший цикл не должен блокировать
	// законный повторный вызов того же инструмента в новых обстоятельствах.
	toolLoopTTLR776 = 30 * time.Minute
	// Ограничение числа моделей в карте — защита памяти.
	toolLoopMaxModelsR776 = 64
)

// toolLoopLimitR776 — действующий предел одинаковых вызовов подряд.
func toolLoopLimitR776() int {
	if currentConfig != nil && currentConfig.ToolLoopLimit != nil && *currentConfig.ToolLoopLimit >= 0 {
		return *currentConfig.ToolLoopLimit
	}
	raw := strings.TrimSpace(os.Getenv("CPPWORKER_TOOL_LOOP_LIMIT"))
	if raw == "" {
		return toolLoopLimitDefaultR776
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return toolLoopLimitDefaultR776
	}
	return n
}

// toolCallSignatureR776 — подпись вызова: имя инструмента + sha256 аргументов.
//
// Аргументы — сырой JSON; нормализуем через Compact, чтобы порядок ключей в
// пределах одного хода не давал разные подписи. Для диагностики в лог уходит
// только подпись, не аргументы (R761: текст клиента в логи нельзя).
func toolCallSignatureR776(name string, args json.RawMessage) string {
	name = strings.TrimSpace(name)
	normalized := []byte(strings.TrimSpace(string(args)))
	if len(normalized) > 0 {
		// Канонизация: разбор в interface{} и обратная сериализация. go
		// сортирует ключи map при Marshal, поэтому {"a":1,"b":2} и
		// {"b":2,"a":1} дают одну подпись (живой риск: клиент/модель могут
		// менять порядок ключей, и цикл обходил бы предохранитель).
		var v interface{}
		if err := json.Unmarshal(normalized, &v); err == nil {
			if b, err := json.Marshal(v); err == nil {
				normalized = b
			}
		} else {
			var buf bytes.Buffer
			if err := json.Compact(&buf, normalized); err == nil {
				normalized = append([]byte(nil), buf.Bytes()...)
			}
		}
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), normalized...))
	return name + ":" + hex.EncodeToString(sum[:6])
}

// toolLoopGuardR776 — счётчик одинаковых вызовов подряд по model+session.
type toolLoopGuardR776 struct {
	mu    sync.Mutex
	byKey map[string]*toolLoopStateR776
	now   func() time.Time
}

type toolLoopStateR776 struct {
	signature string
	count     int
	updatedAt time.Time
}

var toolLoopR776 = &toolLoopGuardR776{
	byKey: map[string]*toolLoopStateR776{},
	now:   time.Now,
}

// toolLoopStateKeyR776 — явная область состояния. Session key is the
// balancer-issued X-Session-ID; direct worker callers without it keep the
// historical model-only fallback.
func toolLoopStateKeyR776(model, sessionKey string) string {
	model = strings.TrimSpace(model)
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return model
	}
	return model + "\x00" + sessionKey
}

// loopLastTwoObservationsDifferR1064 — compare the last two delivered
// observations for one call signature. Only the tail matters: results that
// differ earlier but stabilize later must not disable the guard forever.
func loopLastTwoObservationsDifferR1064(msgs []chatMessage, signature string) bool {
	var last, prev string
	count := 0
	for _, p := range observedPairsR898(msgs) {
		if p.CallSig != signature {
			continue
		}
		prev, last = last, p.ObsSig
		count++
	}
	return count >= 2 && prev != last
}

// observe — учесть вызовы хода и решить, что отдавать клиенту.
//
// Возвращает оставленные вызовы (их может быть 0, если все повторные), подпись,
// при которой сработал предохранитель ("" — не сработал), и число доставленных
// повторов подряд.
func (g *toolLoopGuardR776) observe(model, sessionKey string, calls []ollamaToolCall, limit int, history []chatMessage) ([]ollamaToolCall, string, int) {
	if g == nil || limit <= 0 || len(calls) == 0 {
		return calls, "", 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	key := toolLoopStateKeyR776(model, sessionKey)
	// Чистим протухшие записи.
	for k, st := range g.byKey {
		if now.Sub(st.updatedAt) > toolLoopTTLR776 {
			delete(g.byKey, k)
		}
	}
	if len(g.byKey) > toolLoopMaxModelsR776 {
		// Простейшая эвикция: самая старая запись.
		var oldest string
		var oldestAt time.Time
		for k, st := range g.byKey {
			if oldest == "" || st.updatedAt.Before(oldestAt) {
				oldest, oldestAt = k, st.updatedAt
			}
		}
		delete(g.byKey, oldest)
	}
	st, ok := g.byKey[key]
	if !ok {
		st = &toolLoopStateR776{}
		g.byKey[key] = st
	}
	kept := make([]ollamaToolCall, 0, len(calls))
	for _, call := range calls {
		sig := toolCallSignatureR776(call.Function.Name, call.Function.Arguments)
		if loopLastTwoObservationsDifferR1064(history, sig) {
			// Polling: одинаковые аргументы, но последние два наблюдения
			// различаются. Настоящий цикл начнётся только после стабилизации
			// результата; счётчик доставок для этой сигнатуры начинается заново.
			st.signature, st.count = sig, 0
			st.updatedAt = now
			kept = append(kept, call)
			continue
		}
		if sig == st.signature {
			st.count++
		} else {
			st.signature, st.count = sig, 1
		}
		st.updatedAt = now
		if st.count > limit {
			// LIMIT одинаковых вызовов уже доставлено; этот и последующие
			// того же хода клиенту не отдаём. Возвращаем число ДОСТАВЛЕННЫХ
			// вызовов — именно оно попадает в объяснение и диагностику.
			return kept, sig, limit
		}
		kept = append(kept, call)
	}
	return kept, "", 0
}

// toolLoopTripMessageR776 — текст ответа вместо повторного вызова.
func toolLoopTripMessageR776(signature string, count int) string {
	name := signature
	if i := strings.IndexByte(signature, ':'); i > 0 {
		name = signature[:i]
	}
	return "Инструмент «" + name + "» вызван с теми же аргументами " + strconv.Itoa(count) +
		" раза подряд; следующая попытка остановлена. Результат не изменится, дальнейшие вызовы остановлены. " +
		"Измените аргументы, выберите другой способ проверки или завершите ответ объяснением."
}

// applyToolLoopGuardR776 — применяет предохранитель к вызовам хода.
//
// Возвращает (callsToSend, tripSignature, tripCount). Если tripSignature != "",
// вызывающий обязан не отправлять эти вызовы клиенту, а сделать ход обычным
// текстовым ответом: toolLoopTripMessageR776 — content-дельтой, финальный кадр
// пустой, без tool_calls (R883).
func applyToolLoopGuardR776(model string, calls []ollamaToolCall) ([]ollamaToolCall, string, int) {
	return toolLoopR776.observe(model, "", calls, toolLoopLimitR776(), nil)
}

// applyToolLoopGuardWithPolicyR1061 — R776 with an explicit per-request mode.
// In shadow mode the calls are returned unchanged (the guard only records the
// would-be trip) — this is an operator safety policy, not a new root fix.
func applyToolLoopGuardWithPolicyR1061(model string, calls []ollamaToolCall, mode string, limit int) (kept []ollamaToolCall, trip string, count int, shadow bool) {
	return applyToolLoopGuardWithPolicyForRequestR1064(model, "", calls, mode, limit, nil)
}

// applyToolLoopGuardWithPolicyForRequestR1064 — R776 with the explicit
// session scope and the prior history used for output-aware polling.
func applyToolLoopGuardWithPolicyForRequestR1064(model, sessionKey string, calls []ollamaToolCall, mode string, limit int, history []chatMessage) (kept []ollamaToolCall, trip string, count int, shadow bool) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "on"
	}
	if mode == "off" || limit <= 0 {
		return calls, "", 0, false
	}
	kept, trip, count = toolLoopR776.observe(model, sessionKey, calls, limit, history)
	if trip != "" && mode == "shadow" {
		return calls, trip, count, true
	}
	return kept, trip, count, false
}

// resetToolLoopR776 — сброс истории модели (тесты и смена модели). Удаляет и
// все session-scoped записи этой модели.
func resetToolLoopR776(model string) {
	toolLoopR776.mu.Lock()
	defer toolLoopR776.mu.Unlock()
	for key := range toolLoopR776.byKey {
		if key == model || strings.HasPrefix(key, model+"\x00") {
			delete(toolLoopR776.byKey, key)
		}
	}
}
