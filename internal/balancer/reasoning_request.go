// reasoning_request.go — R910 (2026-12-18): единый разбор явного reasoning-
// сигнала запроса (Ollama /api/chat и OpenAI /v1/chat/completions).
//
// Семантика намеренно совпадает с worker'ом (R777/R778), потому что от этого
// зависит не только диагностика, но и owner-default: владелец модели может
// переключать think без перезагрузки, а балансер должен одинаково понимать,
// что клиент задал явно, а что нет.
package balancer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

// clientReasoningR910 — явный reasoning-сигнал запроса.
// override=nil означает «клиент поле не задавал».
func clientReasoningR910(body []byte, surface string) (override *bool, source string) {
	if len(body) == 0 {
		return nil, ""
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, ""
	}
	if raw, ok := root["think"]; ok {
		if enabled, explicit := thinkEnabledFromRawR910(raw); explicit {
			return boolPtrR910(enabled), "think"
		}
	}
	if surface == "openai" {
		if raw, ok := root["chat_template_kwargs"]; ok {
			if enabled, explicit := enableThinkingFromKwargsR910(raw); explicit {
				return boolPtrR910(enabled), "chat_template_kwargs.enable_thinking"
			}
		}
		if raw, ok := root["reasoning_effort"]; ok {
			if enabled, explicit := reasoningEffortFromRawR910(raw); explicit {
				return boolPtrR910(enabled), "reasoning_effort"
			}
		}
	}
	return nil, ""
}

func boolPtrR910(v bool) *bool { return &v }

// thinkEnabledFromRawR910 — точная копия worker-семантики think:
// null/пусто = не задано; bool = явно; строка ""/false/none/off = выключено;
// прочие строки (true/on/low/medium/high/no/...) = включено.
func thinkEnabledFromRawR910(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 || strings.EqualFold(strings.TrimSpace(string(raw)), "null") {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "", "false", "none", "off":
			return false, true
		default:
			return true, true
		}
	}
	return false, false
}

func enableThinkingFromKwargsR910(raw json.RawMessage) (bool, bool) {
	var kwargs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &kwargs); err != nil {
		return false, false
	}
	value, ok := kwargs["enable_thinking"]
	if !ok {
		return false, false
	}
	return boolFromJSONR910(value)
}

func boolFromJSONR910(raw json.RawMessage) (bool, bool) {
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "on", "yes":
			return true, true
		case "false", "0", "off", "no", "none":
			return false, true
		}
	}
	return false, false
}

func reasoningEffortFromRawR910(raw json.RawMessage) (bool, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "minimal":
		return false, true
	case "low", "medium", "high":
		return true, true
	}
	return false, false
}

// reasoningSurfaceR910 — на каких поверхностях worker реально умеет think/
// reasoning. На /api/generate и /v1/completions он его не читает, поэтому
// подмешивать туда think нельзя.
func reasoningSurfaceR910(path string) string {
	p := strings.TrimSuffix(strings.ToLower(path), "/")
	switch {
	case strings.HasSuffix(p, "/api/chat"):
		return "ollama"
	case strings.HasSuffix(p, "/v1/chat/completions"):
		return "openai"
	default:
		return ""
	}
}

// ownerReasoningOverrideR910 — модель reasoning, которой владеет чат. Возвращает
// (значение, нужно ли подмешивать, обновлённое тело). Явный reasoning клиента
// всегда главнее и, если клиент — владелец, сохраняется как новое состояние.
func (p *Proxy) applyOwnerReasoningR910(r *http.Request, backendID, model string, body []byte) []byte {
	if p == nil || r == nil || backendID == "" || model == "" {
		return body
	}
	surface := reasoningSurfaceR910(r.URL.Path)
	if surface == "" {
		return body
	}
	chat, _ := chatIdentityFromContextR910(r.Context())
	explicit, source := clientReasoningR910(body, surface)
	rec, owned := p.ModelOwnershipR910(backendID, model)
	// R1109: owner-default reasoning — только для exclusive-копии с живым
	// lease. В shared-копии один чат не должен задавать think другим.
	activeOwner := owned && ownershipChatPrivilegesActiveR910(rec, chat.Key)
	if explicit != nil {
		if activeOwner {
			p.setModelOwnershipReasoningR910(backendID, model, chat.Key, *explicit, source)
		}
		// Явный клиентский think не трогаем — worker применит его сам.
		return body
	}
	if !activeOwner || rec.ReasoningOverride == nil {
		return body
	}
	// Если клиент не задал reasoning, подмешиваем состояние модели. Это делает
	// owner-default действующим для всех запросов к копии без перезагрузки и
	// перекрывает worker env/load-time значение.
	newBody, ok := injectTopLevelThinkR910(body, *rec.ReasoningOverride)
	if !ok {
		return body
	}
	return newBody
}

// injectTopLevelThinkR910 — заменить/добавить top-level "think": bool. Для
// /api/chat и /v1/chat/completions это поле читается worker'ом в первую
// очередь. Тело пересобирается как JSON-объект; порядок ключей не гарантируется.
func injectTopLevelThinkR910(body []byte, enabled bool) ([]byte, bool) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return body, false
	}
	raw, _ := json.Marshal(enabled)
	root["think"] = raw
	out, err := json.Marshal(root)
	if err != nil {
		return body, false
	}
	if bytes.Equal(out, body) {
		return body, true
	}
	return out, true
}
