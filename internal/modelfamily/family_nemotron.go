// family_nemotron.go — R1124: семейство NVIDIA Nemotron.
//
// Данные семейства, а не ветки в ядре. Шаблон Nemotron 3 (включая Cascade 3)
// использует ChatML-каркас <|im_start|>/<|im_end|>, thinking-блок
// <think>…</think> и XML-вызов инструментов
// <tool_call><function=…><parameter=…>. Reasoning включён шаблоном по умолчанию;
// конкретная модель может переопределить это профилем (enableReasoning).
package modelfamily

import "strings"

func init() { Register(nemotronFamily{nemotronBase}) }

type nemotronFamily struct{ base }

func (f nemotronFamily) Match(modelName string, _ Meta) bool {
	lower := strings.ToLower(modelName)
	// Nemotron 3/Cascade 3 использует ChatML+thinking. Старые Nemotron Nano v2
	// имеют другой шаблон (SPECIAL_10/11/12) и сюда намеренно не попадают.
	return strings.Contains(lower, "nemotron-3") ||
		strings.Contains(lower, "nemotron3") ||
		strings.Contains(lower, "cascade-3") ||
		strings.Contains(lower, "cascade3")
}

func (f nemotronFamily) CapabilitiesFor(major int) Capabilities {
	return Capabilities{
		// Нативные tool-блоки разбирает llama.cpp по шаблону. Детектор
		// текстовых вызовов остаётся fallback-подсказкой.
		NativeTools:      false,
		ReasoningChannel: true,
		ReasoningDefault: true,
		ToolCallTextForm: "tool_code",
		StopStrings:      []string{"<|im_start|>system", "<|im_start|>user"},
		ServiceMarkers: []string{
			"<|im_start|>", "<|im_end|>",
			"<think>", "</think>",
			"<tool_call>", "</tool_call>",
			"<tool_response>", "</tool_response>",
		},
	}
}

var nemotronBase = base{
	id:       "nemotron",
	priority: 90,
	versions: VersionRange{MinMajor: 3, MaxMajor: 3},
	tokens:   []string{"nemotron", "cascade"},
	notes:    "Nemotron 3/Cascade 3: ChatML; thinking <think>…</think> по умолчанию; XML tool_call <function=…>; reasoning-default задаётся данными",
}
