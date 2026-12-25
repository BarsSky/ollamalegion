// special_markers.go — R1124: reserved placeholder tokens are not visible text.
//
// Some tokenizers ship reserved placeholders like <SPECIAL_30> as special
// tokens. A chat template that never mentions such a token has no instruction
// for the model to emit it; if the engine nevertheless samples it, it must not
// reach the client's content field (or the model's reasoning/tool parser).
//
// The rule is generic and data-driven by the active GGUF chat template:
//   - a <SPECIAL_N> marker mentioned by the template is left untouched;
//   - any other <SPECIAL_N> is dropped from generated text.
//
// This is deliberately narrower than "drop every special token": many
// templates legitimately use named markers (<think>, <|im_start|>, tool markers).
// Those are not matched here and remain visible to the parser.
//
// Streaming: a placeholder can be split across callback chunks by the bridge's
// hold-back buffer, so the filter keeps a suffix that is a prefix of the pattern
// and flushes it at the end of a successful generation.
package main

import (
	"regexp"
	"strings"
	"sync"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

var specialMarkerPattern = regexp.MustCompile(`<SPECIAL_[0-9]+>`)

const specialMarkerLiteralPrefix = "<SPECIAL_"

// specialMarkerFilter removes unreferenced <SPECIAL_n> placeholders.
type specialMarkerFilter struct {
	modelName string
	template  string
	pending   string
	dropped   int
}

func newSpecialMarkerFilter(template string) *specialMarkerFilter {
	if strings.TrimSpace(template) == "" {
		return nil
	}
	return &specialMarkerFilter{template: template}
}

// templateForSpecialMarkerFilter получает активный chat-шаблон загруженной
// модели. Без шаблона правило не применяется: нельзя отличить служебный
// placeholder от легитимного маркера конкретного диалекта.
var specialMarkerTemplateCache sync.Map // modelName -> string

func templateForSpecialMarkerFilter(modelName string) string {
	if strings.TrimSpace(modelName) == "" {
		return ""
	}
	if v, ok := specialMarkerTemplateCache.Load(modelName); ok {
		return v.(string)
	}
	if backend == nil {
		return ""
	}
	tmpl, err := backend.GetChatTemplate(modelName)
	if err != nil {
		return ""
	}
	tmpl = strings.TrimSpace(tmpl)
	if tmpl == "" {
		return ""
	}
	specialMarkerTemplateCache.Store(modelName, tmpl)
	return tmpl
}

func newSpecialMarkerFilterForModel(modelName string) *specialMarkerFilter {
	f := newSpecialMarkerFilter(templateForSpecialMarkerFilter(modelName))
	if f != nil {
		f.modelName = modelName
	}
	return f
}

// Feed прибавляет очередной delta и возвращает безопасный для клиента текст.
func (f *specialMarkerFilter) Feed(chunk string) string {
	if f == nil {
		return chunk
	}
	f.pending += chunk
	var out strings.Builder
	for {
		loc := specialMarkerPattern.FindStringIndex(f.pending)
		if loc == nil {
			break
		}
		match := f.pending[loc[0]:loc[1]]
		if strings.Contains(f.template, match) {
			out.WriteString(f.pending[:loc[1]])
			f.pending = f.pending[loc[1]:]
			continue
		}
		// Unreferenced placeholder: drop it, keep text around it. This line is
		// diagnostics only: it records that the engine emitted a reserved marker
		// and the protocol layer withheld it from content/reasoning/tool parsing.
		if f.dropped == 0 && f.modelName != "" {
			logger.Get().Warnw("R1124: reserved SPECIAL marker filtered from model output",
				"model", f.modelName, "marker", match)
		}
		f.dropped++
		out.WriteString(f.pending[:loc[0]])
		f.pending = f.pending[loc[1]:]
	}
	if hold := specialMarkerPartialSuffixLen(f.pending); hold > 0 {
		out.WriteString(f.pending[:len(f.pending)-hold])
		f.pending = f.pending[len(f.pending)-hold:]
	} else {
		out.WriteString(f.pending)
		f.pending = ""
	}
	return out.String()
}

// Flush возвращает удержанный хвост в конце успешной генерации.
func (f *specialMarkerFilter) Flush() string {
	if f == nil {
		return ""
	}
	out := f.pending
	f.pending = ""
	return out
}

// specialMarkerPartialSuffixLen — длина самого длинного суффикса, который ещё
// может стать <SPECIAL_n> после следующего чанка.
func specialMarkerPartialSuffixLen(s string) int {
	i := strings.LastIndexByte(s, '<')
	if i < 0 {
		return 0
	}
	tail := s[i:]
	if strings.HasPrefix(specialMarkerLiteralPrefix, tail) {
		return len(tail)
	}
	if strings.HasPrefix(tail, specialMarkerLiteralPrefix) {
		rest := tail[len(specialMarkerLiteralPrefix):]
		if rest == "" {
			return len(tail)
		}
		for _, c := range rest {
			if c < '0' || c > '9' {
				return 0
			}
		}
		return len(tail)
	}
	return 0
}

// filterSpecialMarkersInOutput — нестримовый аналог Feed+Flush.
func filterSpecialMarkersInOutput(modelName, output string) string {
	f := newSpecialMarkerFilterForModel(modelName)
	if f == nil || output == "" {
		return output
	}
	return f.Feed(output) + f.Flush()
}

// wrapCallbackForSpecialMarkers — обёртка для потокового callback.
// Возвращает новый callback и функцию завершения; finish надо вызвать после
// успешной генерации, чтобы отдать удержанный хвост.
func wrapCallbackForSpecialMarkers(modelName string, cb bridge.StreamCallback) (bridge.StreamCallback, func() bool) {
	f := newSpecialMarkerFilterForModel(modelName)
	if f == nil || cb == nil {
		return cb, func() bool { return true }
	}
	wrapped := func(token string) bool {
		if out := f.Feed(token); out != "" {
			return cb(out)
		}
		return true
	}
	finish := func() bool {
		if tail := f.Flush(); tail != "" {
			return cb(tail)
		}
		return true
	}
	return wrapped, finish
}

// resetSpecialMarkerTemplateCache — для тестов/перезагрузки модели с тем же
// именем и другим шаблоном.
func resetSpecialMarkerTemplateCache() {
	specialMarkerTemplateCache.Range(func(k, _ any) bool {
		specialMarkerTemplateCache.Delete(k)
		return true
	})
}
