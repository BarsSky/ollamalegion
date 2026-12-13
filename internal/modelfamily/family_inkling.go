// family_inkling.go — R893: Inkling 1/2 в реестре семейств.
//
// ЧТО ЗНАЕМ. Шаблон Inkling — не ChatML: каждый блок закрывается
// <|end_message|>, роли размечены <|message_user|>/<|message_system|>/
// <|message_tool|>, а ассистент — <|message_model|>. Парсер llama.cpp
// (c/llama.cpp/common/parsers/inkling.cpp) уже понимает thinking/text/tool_json;
// этому реестру нужны стоп-строки следующего хода, иначе generic-набор
// (<|end|>/<|user|>) не остановит вывод на границе реплики.
package modelfamily

import "strings"

func init() { Register(inklingFamily{inklingBase}) }

type inklingFamily struct{ base }

func (f inklingFamily) Match(modelName string, _ Meta) bool {
	return strings.Contains(strings.ToLower(modelName), "inkling")
}

func (f inklingFamily) CapabilitiesFor(major int) Capabilities {
	return Capabilities{
		// Нативные блоки разбирает llama.cpp; это подсказка, а не запрет.
		NativeTools:      false,
		ReasoningChannel: true,
		// Следующий ход начинается с одного из этих заголовков. <|end_message|>
		// сюда НЕ входит: он закрывает и thinking-, и text-, и tool-блок.
		StopStrings: []string{"<|message_user|>", "<|message_system|>", "<|message_tool|>"},
		ServiceMarkers: []string{
			"<|message_system|>", "<|message_user|>", "<|message_model|>", "<|message_tool|>",
			"<|content_thinking|>", "<|content_text|>", "<|content_image|>", "<|content_invoke_tool_json|>",
			"<|end_message|>",
		},
	}
}

var inklingBase = base{
	id:       "inkling",
	priority: 95, // конкретнее generic; Qwen/прочие имена не содержит
	versions: VersionRange{MinMajor: 0, MaxMajor: 2},
	tokens:   []string{"inkling"},
	notes:    "блочный шаблон Inkling: <|message_*|>/<|content_*|>, ответ закрывает <|end_message|>",
}
