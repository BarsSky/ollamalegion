package balancer

// context_optimizer_r914.go — R914 C1: подключение контекст-оптимизатора к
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

	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/logger"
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

	// Проактивный режим — явный выбор администратора: жёсткий бюджет или
	// порог ниже 100%. Иначе сохраняем правило «сначала рост окна».
	proactive := cfg.MaxPromptTokens > 0 || cfg.TriggerPct < 100
	var decision windowDecisionR493
	hasDecision := false
	if !proactive {
		d, ok := p.windowDecisionForR493(backendID, model, body, r.URL.Path,
			isStreamingFromBody(r.URL.Path, body))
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
	applied := cfg.Mode != contextopt.ModeShadow && res.Plan.Changed
	contextopt.RecordTrimPlan(cfg.Mode, res.Plan, applied)
	if !res.Plan.Changed {
		return body, false
	}
	if cfg.Mode == contextopt.ModeShadow {
		logger.Get().Debugw("contextopt: shadow plan",
			"path", r.URL.Path, "client", client, "mode", cfg.Mode,
			"tokens_before", res.Plan.BeforeTokens, "tokens_after", res.Plan.AfterTokens,
			"messages_removed", res.Plan.MessagesRemoved,
			"tool_outputs_trimmed", res.Plan.ToolOutputsTrimmed,
			"budget", res.Plan.BudgetTokens)
		return body, false
	}
	logger.Get().Debugw("contextopt: context trimmed",
		"path", r.URL.Path, "client", client, "mode", cfg.Mode,
		"tokens_before", res.Plan.BeforeTokens, "tokens_after", res.Plan.AfterTokens,
		"messages_removed", res.Plan.MessagesRemoved,
		"tool_outputs_trimmed", res.Plan.ToolOutputsTrimmed,
		"marker_added", res.Plan.MarkerAdded, "budget", res.Plan.BudgetTokens)
	return res.Body, true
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
