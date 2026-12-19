package balancer

// context_optimizer.go — R914 C1: подключение контекст-оптимизатора к
// инференс-пути.
//
// ГДЕ ВЫЗЫВАЕТСЯ. В обработчиках /api/chat и /v1/chat/completions до preflight.
// Для /v1/chat/completions guard уже проверил исходную историю клиента; для
// /api/chat guard находится в транспорте и увидит уже сокращённое тело. План
// требует сохранения последних двух пользовательских ходов и всех tool-групп
// целиком, поэтому сверка стража по последнему ходу остаётся корректной.
//
// РОСТ ОКНА. Если оптимизатор не в «проактивном» режиме (maxPromptTokens=0 и
// triggerPct=100), он вмешивается только когда решение окна R493 говорит
// defer/refuse: рост невозможен или заблокирован. Это сохраняет «рост первым»
// для штатного пути. Явный бюджет или triggerPct<100 — осознанный выбор
// администратора в пользу бюджета раньше роста.
//
// Всё логирование — только числа/режим/клиент; текст переписки не пишется.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/tokencount"
)

// contextOptOriginalBodyR914Key — исходное (до оптимизатора) тело запроса.
// Guard и запись ответа обязаны сверять/помнить ход по исходной истории
// клиента, даже если исходящее тело уже сокращено. Значение — []byte,
// копируется при установке, чтобы последующие изменения не гонялись с чтением.
type contextOptOriginalBodyR914Key struct{}

func withContextOptOriginalBodyR914(r *http.Request, body []byte) *http.Request {
	if r == nil || len(body) == 0 {
		return r
	}
	orig := append([]byte(nil), body...)
	return r.WithContext(context.WithValue(r.Context(), contextOptOriginalBodyR914Key{}, orig))
}

func contextOptOriginalBodyR914(r *http.Request, fallback []byte) []byte {
	if r == nil {
		return fallback
	}
	if v, ok := r.Context().Value(contextOptOriginalBodyR914Key{}).([]byte); ok && len(v) > 0 {
		return v
	}
	return fallback
}

// applyContextOptimizerR914 — попытаться сократить тело запроса. Возвращает
// новое тело и true, только если оно реально изменено и режим не shadow.
func (p *Proxy) applyContextOptimizerR914(r *http.Request, backendID, model string, body []byte) ([]byte, bool) {
	store := contextopt.Default()
	if store == nil || p == nil || r == nil || len(body) == 0 || backendID == "" {
		// backendID="" — запрос уйдёт в нативный Ollama-фолбэк или будет
		// отклонён; cppworker-оптимизатор здесь не применяем.
		return body, false
	}
	cfg := store.Current()
	if cfg.Mode == contextopt.ModeOff {
		return body, false
	}
	client := p.getClientName(r)
	if !cfg.AllowsClient(client) {
		return body, false
	}

	// C3: если клиент сам сжимает историю, не спорим с ним. Header и marker
	// проверяются до расчёта окна/плана; история сравнивается по числу
	// сообщений в памяти сессии. Состояние сессий и клиентов не создаётся в
	// shadow, чтобы shadow оставался наблюдательным.
	if cfg.Mode == contextopt.ModeAuto {
		if reason, suppressed := store.ClientSelfCompaction(client); suppressed {
			logger.Get().Debugw("contextopt: client self-compaction already detected; auto disabled",
				"path", r.URL.Path, "client", client, "reason", reason)
			return body, false
		}
	}
	history, historyErr := contextopt.InspectHistory(body)
	selfCompactionReason := ""
	if contextOptClientCompactionHeader(r) {
		selfCompactionReason = "header"
	} else if historyErr == nil && history.ClientCompactionReason != "" {
		selfCompactionReason = history.ClientCompactionReason
	}
	if selfCompactionReason != "" {
		contextopt.RecordSelfCompactionDetected(selfCompactionReason)
		if cfg.Mode != contextopt.ModeShadow {
			store.NoteClientSelfCompaction(client, selfCompactionReason)
		}
		logger.Get().Debugw("contextopt: client compacts history; skip",
			"path", r.URL.Path, "client", client, "reason", selfCompactionReason)
		return body, false
	}

	// C3: сессии ведутся раньше плана, чтобы замечать сокращение истории
	// между ходами. В shadow это отключено (никаких следов).
	var sessionKey, sessionSource string
	if cfg.Mode != contextopt.ModeShadow && historyErr == nil {
		sessionKey, sessionSource = RequestSessionKeyWithSource(r, body)
		if sessionKey != "" {
			store.SessionTouch(sessionKey, sessionSource, model, client)
			shrunk, _ := store.SessionObserveHistory(sessionKey, history.Messages)
			if shrunk {
				contextopt.RecordSelfCompactionDetected("history_shrunk")
				store.NoteClientSelfCompaction(client, "history_shrunk")
				logger.Get().Debugw("contextopt: client history shrank; skip",
					"path", r.URL.Path, "client", client,
					"session", contextopt.SessionPublicID(sessionKey))
				return body, false
			}
		}
	}

	// Проактивный режим — явный выбор администратора: жёсткий бюджет или
	// порог ниже 100%. Иначе сохраняем правило «сначала рост окна».
	proactive := cfg.MaxPromptTokens > 0 || cfg.TriggerPct < 100
	var decision windowDecisionR493
	hasDecision := false
	if !proactive {
		d, ok := p.windowDecisionForR493(backendID, model, body, r.URL.Path,
			streamDecisionR493(r, r.URL.Path, body))
		if !ok {
			return body, false
		}
		if d.Kind != windowDeferR493 && d.Kind != windowRefuseR493 {
			// Влезает, или рост возможен/выполняется — окно первым.
			return body, false
		}
		decision = d
		hasDecision = true
	}

	window := resolveTextWindowForContextOptR914(p, cfg, backendID, model, body, decision, hasDecision, proactive)
	res, err := contextopt.PlanTrim(cfg, window, r.URL.Path, body)
	if err != nil {
		if !errors.Is(err, contextopt.ErrNotChatBody) {
			logger.Get().Debugw("contextopt: plan failed", "error", err,
				"path", r.URL.Path, "mode", cfg.Mode)
		}
		return body, false
	}
	if !res.Plan.Changed {
		contextopt.RecordTrimPlan(cfg.Mode, res.Plan, false)
		return body, false
	}
	if cfg.Mode == contextopt.ModeShadow {
		contextopt.RecordTrimPlan(cfg.Mode, res.Plan, false)
		logger.Get().Debugw("contextopt: shadow plan",
			"path", r.URL.Path, "client", client, "mode", cfg.Mode,
			"tokens_before", res.Plan.BeforeTokens, "tokens_after", res.Plan.AfterTokens,
			"messages_removed", res.Plan.MessagesRemoved,
			"tool_outputs_trimmed", res.Plan.ToolOutputsTrimmed,
			"budget", res.Plan.BudgetTokens)
		return body, false
	}

	// C2: сессии и сводка. Ключ сессии и SessionTouch уже сделаны выше (C3),
	// но только в не-shadow режиме; здесь остаётся лимит сжатий на ход.
	var turnID string
	if sessionKey != "" {
		turnID = contextopt.TurnID(body)
		if cfg.MaxCompactionsPerTurn > 0 &&
			!store.SessionCanCompact(sessionKey, turnID, cfg.MaxCompactionsPerTurn) {
			contextopt.RecordCompactionLimitHit()
			logger.Get().Debugw("contextopt: compaction limit hit",
				"path", r.URL.Path, "client", client,
				"limit", cfg.MaxCompactionsPerTurn, "session", contextopt.SessionPublicID(sessionKey))
			return body, false
		}
	}

	// Готовая сводка применяется только если она влезает в бюджет; иначе
	// остаётся детерминированный trim (безопасная деградация).
	if sessionKey != "" && cfg.Policy == contextopt.PolicyHybrid && cfg.Summary == contextopt.SummaryAsync &&
		len(res.DroppedMessages) > 0 {
		hash := contextopt.HashMessages(res.DroppedMessages)
		if text, state, ok := store.SessionSummary(sessionKey, hash); ok {
			if merged, mergedOK := contextopt.InjectSystemText(res.Body, text); mergedOK {
				afterTokens := tokencount.EstimateBytes(merged)
				if afterTokens <= res.Plan.BudgetTokens {
					res.Body = merged
					res.Plan.AfterTokens = afterTokens
					res.Plan.Exceeded = afterTokens > res.Plan.BudgetTokens
					contextopt.RecordSummaryApplied()
					contextopt.RecordSummaryCacheHit()
					logger.Get().Debugw("contextopt: summary applied",
						"path", r.URL.Path, "session", contextopt.SessionPublicID(sessionKey),
						"tokens_after", afterTokens)
				}
			}
		} else if (state != contextopt.SummaryFailed ||
			store.SessionSummaryRetryAllowed(sessionKey, hash, turnID)) &&
			!store.SessionSummaryPending(sessionKey, hash) {
			if p.startContextOptSummary(store, sessionKey, hash, cfg, backendID, model,
				res.DroppedMessages, res.Plan.MessagesRemoved, res.Plan.ToolOutputsTrimmed,
				contextOptRequestDoneR915(r)) {
				logger.Get().Debugw("contextopt: summary scheduled",
					"path", r.URL.Path, "session", contextopt.SessionPublicID(sessionKey),
					"messages", res.Plan.MessagesRemoved)
			}
		}
	}

	if sessionKey != "" {
		store.SessionNoteCompaction(sessionKey, turnID, res.Plan.BeforeTokens, res.Plan.AfterTokens)
	}

	contextopt.RecordTrimPlan(cfg.Mode, res.Plan, true)
	logger.Get().Debugw("contextopt: context trimmed",
		"path", r.URL.Path, "client", client, "mode", cfg.Mode,
		"tokens_before", res.Plan.BeforeTokens, "tokens_after", res.Plan.AfterTokens,
		"messages_removed", res.Plan.MessagesRemoved,
		"tool_outputs_trimmed", res.Plan.ToolOutputsTrimmed,
		"marker_added", res.Plan.MarkerAdded, "budget", res.Plan.BudgetTokens,
		"summary_policy", cfg.Policy, "summary_mode", cfg.Summary)
	return res.Body, true
}

// contextOptClientCompactionHeader — C3: клиент явно сообщил, что сжал
// историю сам. Заголовок не является текстом переписки и не логируется.
func contextOptClientCompactionHeader(r *http.Request) bool {
	if r == nil {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Client-Compaction")))
	switch v {
	case "", "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// contextOptRequestDoneR915 возвращает контекст только для настоящего
// HTTP-запроса сервера. Ждём его завершения перед фоновой сводкой: тогда
// сводка не конкурирует с текущим ответом за слот same_backend. В прямых
// unit-тестах (httptest.NewRequest без LocalAddrContextKey) возвращаем nil —
// планировщик не должен зависеть от отмены тестового контекста.
func contextOptRequestDoneR915(r *http.Request) context.Context {
	if r == nil {
		return nil
	}
	if r.Context().Value(http.LocalAddrContextKey) == nil {
		return nil
	}
	return r.Context()
}

// resolveTextWindowForContextOptR914 выбирает окно для бюджета. Все источники,
// кроме явного конфига, считаются известными только если >0. Для
// проактивного режима берётся МИНИМУМ известных окон: лучше обрезать чуть
// раньше, чем получить переполнение; явный maxPromptTokens всё равно главнее
// (EffectiveBudget).
func resolveTextWindowForContextOptR914(p *Proxy, cfg contextopt.Config, backendID, model string, body []byte,
	decision windowDecisionR493, hasDecision, proactive bool) int {
	if hasDecision {
		if decision.Loaded > 0 {
			return decision.Loaded
		}
	}
	min := 0
	add := func(v int) {
		if v > 0 && (min == 0 || v < min) {
			min = v
		}
	}
	if cfg.Window > 0 {
		add(cfg.Window)
	}
	if req := ExtractNumCtxFromBody(body); req > 0 {
		add(req)
	}
	if p != nil {
		add(p.loadedPerSeqNCtx(backendID, model))
		add(p.loadedWindowNCtx(backendID, model))
	}
	if min > 0 {
		return min
	}
	if !proactive {
		return 0
	}
	return cfg.Window
}
