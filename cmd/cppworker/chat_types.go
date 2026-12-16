package main

// chat_types.go — типы запросов/ответов /api/chat и их простые методы.
// Вынесено из handlers_chat.go (R628: файл должен оставаться ниже 1500
// непустых строк); поведение и объявления не менялись.

import (
	"encoding/json"
	"strings"
	"time"
)

// ============================================================
// Chat types (Ollama /api/chat)
// ============================================================

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// R66b (2026-09-22): тип изменён с []openAIToolCall на []ollamaToolCall.
	// Ollama-нативные клиенты (Cline CLI, ollama-python, ollama run) шлют и
	// ждут tool_calls[].function.arguments как JSON-ОБЪЕКТ, а не строку
	// (см. openai_types.go: ollamaToolCall принимает обе формы, отдаёт Ollama-форму).
	// Со старым типом запрос второго шага (assistant.tool_calls + tool-результат)
	// падал с 400 `cannot unmarshal object into ... Arguments of type string`.
	ToolCalls  []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Name       string           `json:"name,omitempty"`
	// R66b (2026-09-22): `tool_name` — имя инструмента в tool-сообщении.
	//
	// Ollama-нативная схема для сообщения с результатом инструмента:
	//   {"role":"tool","tool_name":"editor","content":"..."}
	// (OpenAI использует `name` + `tool_call_id`). Реальный Cline CLI 3.0.64 в
	// провайдере "ollama" шлёт ОБА поля: tool_call_id И tool_name — и на втором
	// шаге агентского цикла получал 400 `invalid JSON: json: unknown field
	// "tool_name"`, из-за чего цикл обрывался ровно после первого вызова
	// инструмента (файл создавался, но ответа клиент не получал).
	ToolName string `json:"tool_name,omitempty"`
	// R65d (2026-09-20): images в сообщении (Ollama vision-запросы).
	// До R65d строгий декодер отвечал 400 `unknown field "images"` на любой
	// vision-запрос из OpenWebUI/ollama run. Текстовая часть обрабатывается
	// как обычно; сами изображения требуют mmproj в C-bridge, поэтому пока
	// принимаются и логируются (не падаем — это важнее, чем 400).
	Images []string `json:"images,omitempty"`
	// 2026-07-01: reasoning-контент для reasoning-моделей (qwen3.5, deepseek-r1,
	// gemma-4 и т.п.). В OpenAI-совместимом формате называется `reasoning_content`,
	// в Ollama — `reasoning`. Используется при non-streaming ответе, чтобы клиенты
	// могли отображать think-блок и видимый ответ раздельно.
	Reasoning string `json:"reasoning,omitempty"`

	// R106 (2026-10-11): `thinking` — reasoning-ТЕКСТ ПРЕДЫДУЩЕГО ответа
	// ассистента, который клиент присылает ОБРАТНО в истории сообщений.
	//
	// `message.thinking` — каноническое имя reasoning-поля в Ollama API
	// (docs/architecture/balancer-cppworker-contract.md §4.1). Наши поверхности отдают
	// рассуждения под обоими именами: нативный /api/chat — `reasoning`
	// (handlers_chat.go:1070,1209), трансляция SSE→NDJSON балансера — `thinking`
	// (internal/balancer/llamacpp_translate_resp.go:970), /api/generate —
	// `thinking`. Cline нормализует ответ в своё поле `thinking` и при
	// ПРОДОЛЖЕНИИ СТАРОЙ СЕССИИ отправляет историю назад вместе с ним.
	// Строгий декодер (types.DecodeJSONRequest → DisallowUnknownFields,
	// pkg/types/contract_validation.go:71) отвечал на это
	//
	//	400 {"error":"invalid JSON: json: unknown field \"thinking\""}
	//
	// то есть продолжить сессию было нельзя вообще (живая жалоба 2026-10-11:
	// Cline → балансер :18080, модель qwen3.8-27b).
	//
	// Поле ПРИНИМАЕТСЯ и в промпт НЕ попадает — как и `reasoning` выше: промпт
	// собирается из role+content. Прокинуть thinking в chat template нельзя без
	// расширения bridge.ChatMessage (c/bridge/bridge.go:1272 — только Role и
	// Content), а предыдущие рассуждения большинство шаблонов и не рендерят.
	Thinking string `json:"thinking,omitempty"`

	// ReasoningContent — то же history-echo поле в OpenAI-написании. Клиенты с
	// одним кодом на оба API (и балансер в mixed-режиме) присылают историю в
	// OpenAI-форме и на /api/chat тоже; принимаем, чтобы не ловить тот же 400.
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Stream      bool          `json:"stream"`
	Temperature *float64      `json:"temperature,omitempty"`
	MaxTokens   *int          `json:"max_tokens,omitempty"`
	NumCtx      *int          `json:"num_ctx,omitempty"`
	Tools       []openAITool  `json:"tools,omitempty"`

	// ===== R65d (2026-09-20): полный Ollama-набор полей =====================
	//
	// Аудит 2026-09-20 (находка 1.1) показал: балансер транслировал /api/chat в
	// /v1/chat/completions, но Ollama-поля терялись/отвергались. После R65d
	// Ollama-пути идут в cppworker НАТИВНО (см. internal/balancer/
	// llamacpp_native_path.go), поэтому этот обработчик обязан принимать всё,
	// что реально шлют Ollama-клиенты (OpenWebUI, ollama run/python, Cline в
	// ollama-режиме), — иначе строгий декодер ниже отвечает 400
	// `unknown field "options"`.
	//
	// Options переиспользует generateOptions (types.go:11-30) — единый источник
	// истины для Ollama options.*. До R65d набор жил только в /api/generate, из-за
	// чего /api/chat молча терял top_k/repeat_penalty/seed/min_p/mirostat*.
	Options generateOptions `json:"options"`

	// KeepAlive — Ollama-семантика времени жизни модели ("5m", "0", "-1").
	// До R65d /api/chat его вообще не принимал → клиент не мог ни выгрузить
	// модель, ни продлить её жизнь.
	KeepAlive json.RawMessage `json:"keep_alive,omitempty"`

	// Format — "json", "" (свободный текст) ИЛИ объект JSON-схемы
	// (structured outputs). RawMessage, потому что Ollama допускает оба типа.
	Format json.RawMessage `json:"format,omitempty"`

	// Grammar — R862 (2026-12-07): GBNF-грамматика структурированного вывода.
	// До R862 поле принималось ради совместимости и терялось: агент, просивший
	// JSON/tool-call по грамматике, получал свободный текст.
	Grammar *string `json:"grammar,omitempty"`

	// LogitBias — R862: смещения логитов по токенам (OpenAI-совместимо,
	// ключи — id токенов). Применяется мостом первым фильтром сэмплеров.
	LogitBias map[string]float64 `json:"logit_bias,omitempty"`

	// Think — включить/выключить reasoning у thinking-моделей (qwen3, gemma-4,
	// deepseek-r1). Может быть bool или строкой ("low"/"medium"/"high").
	Think json.RawMessage `json:"think,omitempty"`

	// System/Template/Raw — Ollama-семантика переопределения промпта.
	System   string `json:"system,omitempty"`
	Template string `json:"template,omitempty"`
	Raw      bool   `json:"raw,omitempty"`

	// Truncate — обрезать историю, чтобы влезть в контекст (Ollama >= 0.1.x).
	Truncate *bool `json:"truncate,omitempty"`

	// Options для logprobs (Ollama 0.9+). Принимаем, чтобы не падать 400;
	// фактическая выдача logprobs зависит от поддержки в C-bridge.
	Logprobs    *bool `json:"logprobs,omitempty"`
	TopLogprobs *int  `json:"top_logprobs,omitempty"`

	// ToolChoice — R66b (2026-09-22): управление выбором инструмента в
	// Ollama-нативном /api/chat ("auto" | "none" | "required" | {"type":"function",...}).
	//
	// Это НЕ поле Ollama-протокола, но реальный Cline CLI (провайдер "ollama",
	// v3.0.63) ВСЕГДА шлёт его вместе с tools[] — зафиксировано захватом payload'а
	// в scripts/mock_capture_server.js:
	//
	//	{"model":..., "messages":[...], "options":{"num_ctx":32768},
	//	 "tools":[...25 функций...], "tool_choice":"auto", "stream":true}
	//
	// До этого фикса строгий декодер отвечал 400 `invalid JSON: json: unknown
	// field "tool_choice"`, Cline получал "Bad Request" на первой же итерации
	// (6 ретраев → agent_error) и не мог вызвать НИ ОДИН инструмент, то есть
	// клиент был полностью неработоспособен против cppworker.
	//
	// Семантика: "none" — tools не инжектятся в system prompt и tool_calls не
	// парсятся (клиент явно просит ответ без инструментов); "auto"/"required"/
	// конкретная функция — прежнее поведение (llama.cpp сам решает по grammar,
	// см. c/llama.cpp/common/chat.cpp: common_chat_tool_choice_parse_oaicompat).
	// OpenAI-путь /v1/chat/completions уже принимал это поле (handlers_openai.go:99).
	ToolChoice json.RawMessage `json:"tool_choice,omitempty"`

	// MaxOutputTokens — R69 (2026-09-23): реальный Cline (VS Code extension +
	// CLI, провайдер "ollama") шлёт ЭТО поле вместе с tools[] — как и
	// tool_choice в R66b. Ollama-протокол такого поля не знает (у него
	// options.num_predict), но строгий декодер отвечал
	//   400 {"error":"invalid JSON: json: unknown field \"max_output_tokens\""}
	// на каждом запросе: клиент показывал ошибку и не мог выполнить ни одного
	// действия (скриншот пользователя 2026-09-23).
	//
	// Принимаем как алиас: используется, если клиент НЕ задал num_predict
	// (options.num_predict) и max_tokens (top-level).
	MaxOutputTokens *int `json:"max_output_tokens,omitempty"`

	// ReasoningBudget — R784 (2026-11-27): сколько токенов модель имеет права
	// думать. -1/отсутствует = выключено (поведение до R784), 0 = закрыть блок
	// немедленно, N > 0 = бюджет. По исчерпании бюджетa генерация ПРИНУДИТЕЛЬНО
	// выдаёт маркер закрытия блока, и остаток num_predict достаётся ответу —
	// так же, как llama.cpp `--reasoning-budget`. Это не «отключить
	// размышления»: они остаются, но перестают съедать весь ответ.
	ReasoningBudget *int `json:"reasoning_budget,omitempty"`

	// _keepAliveDuration — результат parseKeepAlive(req.KeepAliveRaw); не из JSON.
	_keepAliveDuration time.Duration `json:"-"`
}

// toolsDisabledByChoice — true, если клиент явно запретил инструменты// (`tool_choice:"none"`). Все прочие значения ("auto", "required", объект
// конкретной функции, отсутствие поля, невалидный JSON) означают «инструменты
// разрешены» — так же ведёт себя upstream llama.cpp.
func toolsDisabledByChoice(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		// Объект {"type":"function",...} или что-то ещё — инструменты разрешены.
		return false
	}
	return strings.EqualFold(strings.TrimSpace(s), "none")
}

type chatResponse struct {
	Model         string      `json:"model"`
	CreatedAt     string      `json:"created_at"`
	Message       chatMessage `json:"message"`
	Done          bool        `json:"done"`
	TotalDuration int64       `json:"total_duration,omitempty"`
	// R176 (2026-10-19): СОСТАВ ОТВЕТА нативной поверхности.
	//
	// ЧЕГО НЕ ХВАТАЛО. Не-стрим `/api/chat` отдавал model/created_at/message/done/
	// total_duration — и ни одного счётчика токенов, хотя в стриме финальный чанк
	// их отдаёт (см. ниже по файлу), а `/api/generate` отдаёт. Клиенты (OpenWebUI,
	// Cline, localai-совместимые) считают по ним цену и скорость ответа: без полей
	// «tokens/s» в UI не из чего построить, и это ровно та жалоба, из-за которой
	// разбирались с «нереальной скоростью».
	//
	// ЧЕСТНО О ГРАНИЦАХ. Счётчики здесь — результат токенизации текста (тем же
	// токенизатором модели), а не внутренние счётчики llama.cpp: мост в не-стрим
	// пути их не возвращает. Длительностей (eval_duration/prompt_eval_duration) не
	// выдумываем: в не-стриме мы их не измеряем, а подставить total_duration значило
	// бы соврать (клиент получил бы «tokens/s», посчитанный непонятно от чего).
	PromptEvalCount int    `json:"prompt_eval_count,omitempty"`
	EvalCount       int    `json:"eval_count,omitempty"`
	DoneReason      string `json:"done_reason,omitempty"`
}

// effectiveToolName — имя инструмента в tool-сообщении: `name` (OpenAI) или
// `tool_name` (Ollama). R66b: нужно потому, что Ollama-клиенты (Cline CLI,
// ollama-python) заполняют именно `tool_name`.
func (m chatMessage) effectiveToolName() string {
	if m.Name != "" {
		return m.Name
	}
	return m.ToolName
}
