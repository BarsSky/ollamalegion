// truncation_notice.go — R793 (2026-11-27): сообщение об обрезанном ответе в WebUI.
//
// ЖИВАЯ ЖАЛОБА (дважды). «Не хватило на ответ контекста клиенту OpenWebUI, но
// балансер никак это не обработал — к примеру, не отписал, что не хватает размера
// для полного ответа». R790 уже СОБИРАЛ факты (секция truncations в диагностике),
// но увидеть их можно было только открыв страницу «Диагностика»: в момент, когда
// это происходит, оператор смотрит на монитор/чат, а не на JSON сводки.
//
// ЧТО ДЕЛАЕМ. На каждое обрезание (done_reason=length / finish_reason=length)
// публикуем УВЕДОМЛЕНИЕ в тот же SSE-канал, что и остальные события балансера
// (/api/v1/events). В WebUI это:
//   - колокольчик (severity=warning, текст и модель);
//   - ПОСТОЯННАЯ панель предупреждений над страницей (notice-bar показывает
//     warning и выше, пока оператор не нажмёт «Понятно»), — то есть сообщение
//     не исчезает само и не требует открывать отдельную вкладку;
//   - карточка «Обрезанные ответы» в диагностике остаётся для истории и частоты.
//
// ПОЧЕМУ НЕ КАДР В СТРИМ. Формат ответа уже отдан клиенту; синтетический кадр
// OpenWebUI/Cline показывают как часть ответа либо считают протокольной ошибкой
// (подробно — R790). Поэтому «сказать клиенту» здесь = сказать ОПЕРАТОРУ в WebUI.
//
// ДЕДУПЛИКАЦИЯ. Один обрезанный ход в длинной сессии — норма, а не авария; без
// ограничения колокольчик и ring buffer (100 событий) забивались бы копиями.
// Правило: не чаще одного уведомления на модель в минуту; числа в тексте — от
// ПЕРВОГО события окна, а счётчик повторов окна идёт в data.repeats_window.
package balancer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"ollama-loadbalancer/internal/settings"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// truncationNoticeEveryR793 — минимальный интервал между уведомлениями по одной
// модели. Переменная (а не const), чтобы тест мог включить/выключить окно.
var truncationNoticeEveryR793 = time.Minute

// truncationProbeBudgetR801 — бюджет, ниже которого «обрезание» считается
// пробой (R801, 2026-11-29).
//
// ЖИВАЯ КАРТИНКА. Панель «Требует внимания» показывала три одинаковых
// предупреждения по food-1.5b-v2-f16: prompt 30 токенов, ответ 1 токен,
// /api/chat. Это не клиент, которому не хватило размера, а прогрев: клиент
// (D:\Food, lib/llm.js warmup()) намеренно просит num_predict=1, чтобы поднять
// модель в память. Модель исполнила контракт — done_reason=length здесь
// ОЖИДАЕМ, и просить оператора «увеличить max_tokens» не за что.
//
// Правило: если клиент сам поставил крошечный бюджет и ответ в него уложился —
// в диагностике не учитываем и уведомление не шлём. Всё остальное (реальный
// обрыв на длинном ответе, исчерпание окна) идёт прежним путём.
//
// Ручки (горячие настройки WebUI → «Настройки» → группа auto_continue):
// LB_TRUNCATION_PROBE_BUDGET (default 4; 0 — правило выключено),
// LB_TRUNCATION_NOTICE=0 — не показывать уведомления вовсе (учёт в
// диагностике при этом остаётся).
var truncationProbeBudgetR801 = 4

// truncationProbeBudgetLimitR801 — бюджет проб (0 = выключено). Читается из
// реестра горячих настроек: оператор меняет значение в WebUI без рестарта.
func truncationProbeBudgetLimitR801() int {
	if v, ok := settings.HotInt("LB_TRUNCATION_PROBE_BUDGET"); ok {
		if v < 0 {
			return 0
		}
		return int(v)
	}
	return truncationProbeBudgetR801
}

// truncationNoticeMutedR801 — оператор выключил уведомления (учёт остаётся).
func truncationNoticeMutedR801() bool {
	if v, ok := settings.HotInt("LB_TRUNCATION_NOTICE"); ok {
		return v == 0
	}
	return false
}

// truncationIsProbeR801 — событие является пробой клиента, а не обрезанным
// ответом: бюджет задан, он крошечный, и модель в него уложилась.
func truncationIsProbeR801(ev TruncationEventR790) bool {
	limit := truncationProbeBudgetLimitR801()
	if limit <= 0 || ev.RequestedBudget <= 0 || ev.RequestedBudget > limit {
		return false
	}
	// Один токен запаса: часть апстримов отдаёт на последнем токене уже
	// сформированный EOS-кадр, поэтому eval_count может быть на единицу больше.
	return ev.EvalTokens <= ev.RequestedBudget+1
}

// truncationNoticeMaxKeysR793 — предел карты «когда последний раз сообщали»:
// модели приходят от клиентов, и карта не должна расти безгранично.
const truncationNoticeMaxKeysR793 = 512

var (
	truncationNoticeMuR793 = sync.Mutex{}
	// truncationNoticeAtR793 — ключ «прокси|модель» → время последнего уведомления.
	truncationNoticeAtR793   = map[string]time.Time{}
	truncationNoticeSeenR793 = map[string]int{}
)

// noteTruncationR793 — учесть обрезанный ответ и (не чаще раза в минуту на
// модель) отправить уведомление в WebUI.
//
// Учёт (RecordTruncationR790) выполняется ВСЕГДА: диагностика должна видеть
// каждый случай, даже если оператору не показываем каждый.
func (p *Proxy) noteTruncationR793(ev TruncationEventR790) {
	// R801: проба клиента (num_predict=1 у прогрева) — не «нехватка размера».
	// Учёт в диагностике тоже пропускаем: иначе карточка «Обрезанные ответы»
	// показывала бы частоту прогревов, а не реальных обрезаний.
	if truncationIsProbeR801(ev) {
		if lg := logger.Get(); lg != nil {
			lg.Debugw("R801: крошечный бюджет клиента — проба, а не обрезанный ответ",
				"backend", ev.BackendID, "model", ev.Model, "path", ev.Path,
				"requested_budget", ev.RequestedBudget, "eval_tokens", ev.EvalTokens)
		}
		return
	}
	RecordTruncationR790(ev)
	if p == nil || p.eventBus == nil {
		return
	}
	if truncationNoticeMutedR801() {
		return
	}
	key := fmt.Sprintf("%p|%s", p, ev.Model)
	now := time.Now()

	truncationNoticeMuR793.Lock()
	prev, seen := truncationNoticeAtR793[key]
	if seen && now.Sub(prev) < truncationNoticeEveryR793 {
		truncationNoticeSeenR793[key]++
		truncationNoticeMuR793.Unlock()
		return
	}
	if len(truncationNoticeAtR793) > truncationNoticeMaxKeysR793 {
		for k, at := range truncationNoticeAtR793 {
			if now.Sub(at) >= truncationNoticeEveryR793 {
				delete(truncationNoticeAtR793, k)
				delete(truncationNoticeSeenR793, k)
			}
		}
	}
	repeats := truncationNoticeSeenR793[key] + 1
	truncationNoticeAtR793[key] = now
	truncationNoticeSeenR793[key] = 0
	truncationNoticeMuR793.Unlock()

	msg := truncationNoticeMessageR793(ev)
	p.eventBus.Publish(types.Event{
		Type:      types.EventNotification,
		Timestamp: now,
		BackendID: ev.BackendID,
		Model:     ev.Model,
		Severity:  types.SeverityWarning,
		Source:    "truncation",
		Message:   msg,
		Data: map[string]interface{}{
			"event_kind":       "truncation",
			"path":             ev.Path,
			"done_reason":      ev.DoneReason,
			"prompt_tokens":    ev.PromptTokens,
			"eval_tokens":      ev.EvalTokens,
			"content_bytes":    ev.ContentBytes,
			"reasoning_chars":  ev.ReasoningChars,
			"hint":             ev.Hint,
			"repeats_window":   repeats,
			"notice_every_sec": int(truncationNoticeEveryR793.Seconds()),
		},
	})
	if logger.Get() != nil {
		logger.Get().Warnw("R793: уведомление об обрезанном ответе отправлено в WebUI",
			"backend", ev.BackendID, "model", ev.Model, "path", ev.Path,
			"prompt_tokens", ev.PromptTokens, "eval_tokens", ev.EvalTokens,
			"repeats_window", repeats, "message", msg)
	}
}

// truncationNoticeMessageR793 — текст для колокольчика и панели: ЧТО кончилось,
// ЧЬИ это числа и ЧТО сделать. Без «модель виновата»: кончился бюджет/окно.
func truncationNoticeMessageR793(ev TruncationEventR790) string {
	reason := "упёрлась в num_predict (max_tokens клиента)"
	if ev.DoneReason != "" && ev.DoneReason != "length" {
		reason = "причина: " + ev.DoneReason
	}
	msg := fmt.Sprintf("Не хватает размера на полный ответ: модель %s обрезана (%s)", ev.Model, reason)
	if ev.PromptTokens > 0 || ev.EvalTokens > 0 {
		msg += fmt.Sprintf("; prompt %d токенов, ответ %d токенов", ev.PromptTokens, ev.EvalTokens)
	}
	if ev.Path != "" {
		msg += ", путь " + ev.Path
	}
	msg += ". Увеличьте max_tokens (num_predict) или окно num_ctx, либо сократите историю/вложения."
	return msg
}

// noteTruncationFromBodyR793 — учёт обрезанного НЕ-стримингового ответа.
//
// Обе поверхности: Ollama (`done_reason`) и OpenAI (`choices[].finish_reason`).
// Без этого уведомление приходило бы только на стриминговых клиентах, а
// не-стриминговые запросы (их умеет OpenWebUI) молча теряли бы тот же факт.
// reqBody — тело ЗАПРОСА клиента (R801): из него читается бюджет ответа, чтобы
// прогрев с num_predict=1 не выглядел обрезанным ответом. Может быть nil.
func (p *Proxy) noteTruncationFromBodyR793(body []byte, model, backendID, path string, reqBody []byte) {
	if len(body) == 0 {
		return
	}
	reason, promptTok, evalTok := truncationFromJSONR793(body)
	if reason != "length" {
		return
	}
	p.noteTruncationR793(TruncationEventR790{
		BackendID:       backendID,
		Model:           model,
		Path:            path,
		DoneReason:      reason,
		PromptTokens:    promptTok,
		EvalTokens:      evalTok,
		ContentBytes:    len(body),
		RequestedBudget: ClientOutputBudget(reqBody),
	})
}

// truncationFromJSONR793 — вытащить (reason, prompt, eval) из тела ответа.
//
// Разбираем только известные поля: тело может быть Ollama-форматом
// ({done_reason, prompt_eval_count, eval_count}) либо OpenAI
// ({choices:[{finish_reason}], usage:{prompt_tokens, completion_tokens}}).
func truncationFromJSONR793(body []byte) (reason string, promptTokens, evalTokens int) {
	var ollama struct {
		DoneReason      string `json:"done_reason"`
		PromptEvalCount int    `json:"prompt_eval_count"`
		EvalCount       int    `json:"eval_count"`
	}
	if json.Unmarshal(body, &ollama) == nil && ollama.DoneReason != "" {
		return ollama.DoneReason, ollama.PromptEvalCount, ollama.EvalCount
	}
	var openai struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &openai) == nil {
		for _, ch := range openai.Choices {
			if ch.FinishReason != "" {
				return ch.FinishReason, openai.Usage.PromptTokens, openai.Usage.CompletionTokens
			}
		}
	}
	return "", 0, 0
}

// truncationFromSSELineR793 — строка SSE (data: {...}) с finish_reason=length.
//
// Для /v1-стрима: usage-чанк с числами и finish-чанк могут приходить раздельно,
// поэтому числа не обязательны — важен сам факт «ответ обрезан».
func truncationFromSSELineR793(line []byte) (reason string, promptTokens, evalTokens int) {
	payload := bytes.TrimSpace(line)
	if bytes.HasPrefix(payload, []byte("data:")) {
		payload = bytes.TrimSpace(payload[len("data:"):])
	}
	if len(payload) == 0 || payload[0] != '{' {
		return "", 0, 0
	}
	return truncationFromJSONR793(payload)
}

// ResetTruncationNoticesR793 — сброс окна уведомлений (тесты и ручная диагностика).
func ResetTruncationNoticesR793() {
	truncationNoticeMuR793.Lock()
	truncationNoticeAtR793 = map[string]time.Time{}
	truncationNoticeSeenR793 = map[string]int{}
	truncationNoticeMuR793.Unlock()
}
