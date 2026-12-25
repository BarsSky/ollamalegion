package cppbackend

import (
	"fmt"
	"ollama-loadbalancer/c/bridge"
	"sync"
)

// chatTemplateMu — сериализация вызовов chat template (R91, 2026-10-08).
//
// ЗАЧЕМ. llama_chat_apply_template / common_chat_templates_apply внутри держат
// СОБСТВЕННОЕ кэшированное состояние шаблона (minja-парсер) и не потокобезопасны.
// cppworker при этом обслуживает несколько запросов параллельно (n_parallel=2,
// плюс /api/chat и /v1/chat/completions), и каждый строит промпт на своём
// goroutine — то есть два вызова легко заходят в C одновременно.
//
// Живое следствие (нагрузочный прогон 2026-10-08, gemma-4, n_ctx=65536):
// SIGSEGV в bridge_apply_chat_template «signal arrived during cgo execution» —
// процесс падал целиком. Гонка такого класса воспроизводится не всегда, поэтому
// кроме recover() в cmd/cppworker (chat_template_guard.go) нужна и защита от
// одновременного входа.
//
// ЦЕНА: применение шаблона — короткая CPU-операция без GPU, поэтому сериализация
// почти не влияет на пропускную способность, а падение узла стоит куда дороже.
var chatTemplateMu sync.Mutex

// ApplyChatTemplate applies GGUF chat template to messages for a model.
// If no template is embedded in GGUF — returns bridge.ErrNoChatTemplate
// (caller can fallback to raw completion).
func (b *Backend) ApplyChatTemplate(modelName, system string, messages []bridge.ChatMessage, addAss bool) (string, error) {
	inst, err := b.getModelInstance(modelName)
	if err != nil {
		return "", err
	}
	if inst.handle == nil {
		return "", fmt.Errorf("model %s has no loaded handle", modelName)
	}
	chatTemplateMu.Lock()
	defer chatTemplateMu.Unlock()
	return inst.handle.ApplyChatTemplate(system, messages, addAss)
}

// ApplyChatTemplateWithThinking — Round 14b (2026-07-28): native enable_thinking
// через C++ API common_chat_templates_apply (см. c/bridge/csrc/chat_thinking.cpp).
//
// Применяет chat template с native enable_thinking параметром. Для моделей
// с Jinja enable_thinking variable (Qwen3-thinking, DeepSeek-R1) это даёт
// правильное thinking tag emission. Для моделей без такой variable
// (gemma-4-it, llama-3-it) — supportsThinking=false, caller решает что
// делать (наш fallback — soft prompt injection, см. handlers_chat.go).
//
// Параметры:
//
//	modelName         — загруженная модель
//	chatTemplateOverride — кастомный Jinja template ("" = use GGUF default)
//	messages          — список chat-сообщений (включая system если нужно)
//	enableThinking    — true = native thinking mode
//	addGenerationPrompt — true = добавить assistant turn tokens в конец
//
// Возвращает:
//
//	prompt            — formatted prompt
//	supportsThinking  — true если template поддерживает thinking
//	error             — nil / generic error
func (b *Backend) ApplyChatTemplateWithThinking(
	modelName, chatTemplateOverride string,
	messages []bridge.ChatMessage,
	enableThinking, addGenerationPrompt bool,
) (string, bool, error) {
	inst, err := b.getModelInstance(modelName)
	if err != nil {
		return "", false, err
	}
	if inst.handle == nil {
		return "", false, fmt.Errorf("model %s has no loaded handle", modelName)
	}
	// Тот же мьютекс, что и в ApplyChatTemplate: native-путь и legacy-путь ходят
	// в одно и то же не потокобезопасное состояние шаблона (см. chatTemplateMu).
	chatTemplateMu.Lock()
	defer chatTemplateMu.Unlock()
	return inst.handle.ApplyChatTemplateWithThinking(
		chatTemplateOverride, messages, enableThinking, addGenerationPrompt,
	)
}

// ApplyChatTemplateWithTools — R434 (2026-11-05): рендер шаблона ВМЕСТЕ с
// инструментами запроса.
//
// Возвращает:
//
//	prompt          — готовый промпт
//	supportsThinking — шаблон поддерживает native enable_thinking
//	toolsRendered   — шаблон НАРИСОВАЛ секцию инструментов (иначе вызывающий
//	                  обязан добавить текстовую преамбулу как fallback)
//	toolFormat      — common_chat_format, которым llama.cpp видит вызовы
//	                  (0 = CONTENT_ONLY)
func (b *Backend) ApplyChatTemplateWithTools(
	modelName, chatTemplateOverride string,
	messages []bridge.ChatMessage,
	toolsJSON string,
	enableThinking, addGenerationPrompt bool,
) (string, bool, bool, int, error) {
	inst, err := b.getModelInstance(modelName)
	if err != nil {
		return "", false, false, 0, err
	}
	if inst.handle == nil {
		return "", false, false, 0, fmt.Errorf("model %s has no loaded handle", modelName)
	}
	// Тот же мьютекс, что и в ApplyChatTemplate: native-путь ходит в одно и то же
	// не потокобезопасное состояние шаблона (см. chatTemplateMu).
	chatTemplateMu.Lock()
	defer chatTemplateMu.Unlock()
	return inst.handle.ApplyChatTemplateWithTools(
		chatTemplateOverride, messages, toolsJSON, enableThinking, addGenerationPrompt,
	)
}

// NewChatParseSession — R867 (2026-12-09): сессия структурного разбора ответа.
//
// Тот же вход, что у ApplyChatTemplateWithTools (шаблон рисует и промпт, и
// PEG-парсер через auto-parser llama.cpp), но возвращает не промпт, а сессию:
// воркер отдаёт ей куски сгенерированного текста и получает content,
// reasoning_content и tool_calls полями, без поиска маркеров.
func (b *Backend) NewChatParseSession(
	modelName, chatTemplateOverride, toolsJSON string,
	messages []bridge.ChatMessage,
	enableThinking, addGenerationPrompt bool,
) (*bridge.ChatParseSession, int, error) {
	inst, err := b.getModelInstance(modelName)
	if err != nil {
		return nil, 0, err
	}
	if inst.handle == nil {
		return nil, 0, fmt.Errorf("model %s has no loaded handle", modelName)
	}
	// Создание сессии применяет chat-шаблон (то же не потокобезопасное
	// состояние, что у ApplyChatTemplate) — держим общий мьютекс.
	chatTemplateMu.Lock()
	defer chatTemplateMu.Unlock()
	return inst.handle.NewChatParseSession(
		chatTemplateOverride, toolsJSON, messages, enableThinking, addGenerationPrompt,
	)
}

// GetChatTemplate returns raw chat template from GGUF of a model.
func (b *Backend) GetChatTemplate(modelName string) (string, error) {
	inst, err := b.getModelInstance(modelName)
	if err != nil {
		return "", err
	}
	if inst.handle == nil {
		return "", fmt.Errorf("model %s has no loaded handle", modelName)
	}
	return inst.handle.GetChatTemplate()
}

// GetSpecialTokens returns the vocabulary's control/user-defined/unknown/EOG
// token texts (R1126). The worker subtracts tokens referenced by the active
// chat template and drops the rest from generated text. The set is read-only
// for the model lifetime, so it is cached by model name.
var specialTokenCache sync.Map // modelName -> []string

func (b *Backend) GetSpecialTokens(modelName string) ([]string, error) {
	if v, ok := specialTokenCache.Load(modelName); ok {
		return v.([]string), nil
	}
	inst, err := b.getModelInstance(modelName)
	if err != nil {
		return nil, err
	}
	if inst.handle == nil {
		return nil, fmt.Errorf("model %s has no loaded handle", modelName)
	}
	tokens, err := inst.handle.GetSpecialTokens()
	if err != nil {
		return nil, err
	}
	specialTokenCache.Store(modelName, tokens)
	return tokens, nil
}

// ============================================================
// GPU управление
// ============================================================
