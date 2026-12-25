// special_markers.go — R1124/R1126: reserved special tokens are not visible text.
//
// Some tokenizers ship reserved placeholders or named control tokens
// (<SPECIAL_30>, <|im_end|>, <channel|>, ...). A chat template that never
// references a token has no instruction for the model to emit it; if the
// engine nevertheless samples it, it must not reach the client's content field
// (or the model's reasoning/tool parser).
//
// R1126 makes the rule fully data-driven:
//   - the tokenizer's control/user-defined/unknown/EOG token texts are read
//     from the loaded model (bridge.GetSpecialTokens);
//   - a token mentioned by the active GGUF chat template is protocol and stays;
//   - every other special token is dropped from generated text;
//   - if the model exposes no token list (stub/old bridge), the original
//     <SPECIAL_n> placeholder rule remains as a safe fallback.
//
// This is deliberately aware of the active template, not a hardcoded list of
// model families. Ordinary markup (<b>, <foo>) is untouched unless the
// tokenizer itself identifies it as a special token.
//
// Streaming: a token can be split across callback chunks by the bridge's
// hold-back buffer, so the filter keeps a suffix that is a prefix of any dropped
// token (or of <SPECIAL_n>) and flushes it at the end of a successful generation.
package main

import (
	"regexp"
	"sort"
	"strings"
	"sync"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/pkg/logger"
)

var specialMarkerPattern = regexp.MustCompile(`<SPECIAL_[0-9]+>`)

const specialMarkerLiteralPrefix = "<SPECIAL_"

type specialMarkerModelPolicy struct {
	template string
	tokens   []string
}

// specialMarkerFilter removes unreferenced special tokens (and, as a fallback,
// unreferenced <SPECIAL_n> placeholders).
type specialMarkerFilter struct {
	modelName  string
	template   string
	dropTokens []string
	pending    string
	dropped    int
}

func newSpecialMarkerFilter(template string) *specialMarkerFilter {
	return newSpecialTokenFilter(template, nil)
}

// newSpecialTokenFilter builds the filter from the active template and the
// tokenizer's special-token texts. An empty token list keeps the placeholder
// fallback.
func newSpecialTokenFilter(template string, specialTokens []string) *specialMarkerFilter {
	template = strings.TrimSpace(template)
	if template == "" {
		return nil
	}
	return &specialMarkerFilter{
		template:   template,
		dropTokens: specialDropTokensR1126(template, specialTokens),
	}
}

// specialDropTokensR1126 subtracts tokens referenced by the active template.
// A token that is a substring of an allowed protocol token is also kept, since
// dropping it could damage that allowed token while streaming.
func specialDropTokensR1126(template string, specialTokens []string) []string {
	if len(specialTokens) == 0 {
		return nil
	}
	allowed := make([]string, 0, len(specialTokens))
	for _, tok := range specialTokens {
		if tok == "" {
			continue
		}
		if strings.Contains(template, tok) {
			allowed = append(allowed, tok)
		}
	}
	seen := make(map[string]bool, len(specialTokens))
	drop := make([]string, 0, len(specialTokens))
	for _, tok := range specialTokens {
		if tok == "" || seen[tok] {
			continue
		}
		seen[tok] = true
		if strings.Contains(template, tok) {
			continue
		}
		inner := false
		for _, a := range allowed {
			if strings.Contains(a, tok) {
				inner = true
				break
			}
		}
		if inner {
			continue
		}
		drop = append(drop, tok)
	}
	sort.SliceStable(drop, func(i, j int) bool {
		if len(drop[i]) != len(drop[j]) {
			return len(drop[i]) > len(drop[j])
		}
		return drop[i] < drop[j]
	})
	return drop
}

// templateForSpecialMarkerPolicy получает активный chat-шаблон и список
// спецтокенов загруженной модели. Без шаблона правило не применяется: нельзя
// отличить служебный placeholder от легитимного маркера конкретного диалекта.
var specialMarkerTemplateCache sync.Map // modelName -> specialMarkerModelPolicy

func specialMarkerPolicyForModel(modelName string) (string, []string) {
	if strings.TrimSpace(modelName) == "" {
		return "", nil
	}
	if v, ok := specialMarkerTemplateCache.Load(modelName); ok {
		p := v.(specialMarkerModelPolicy)
		return p.template, p.tokens
	}
	if backend == nil {
		return "", nil
	}
	tmpl, err := backend.GetChatTemplate(modelName)
	if err != nil {
		return "", nil
	}
	tmpl = strings.TrimSpace(tmpl)
	if tmpl == "" {
		return "", nil
	}
	tokens, _ := backend.GetSpecialTokens(modelName)
	policy := specialMarkerModelPolicy{template: tmpl, tokens: tokens}
	specialMarkerTemplateCache.Store(modelName, policy)
	return tmpl, tokens
}

func newSpecialMarkerFilterForModel(modelName string) *specialMarkerFilter {
	tmpl, tokens := specialMarkerPolicyForModel(modelName)
	f := newSpecialTokenFilter(tmpl, tokens)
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
		start, end, marker, placeholder, ok := f.nextDropCandidate()
		if !ok {
			break
		}
		// An allowed <SPECIAL_n> mentioned by the template is protocol text;
		// pass it through and continue scanning after it.
		if placeholder && strings.Contains(f.template, marker) {
			out.WriteString(f.pending[:end])
			f.pending = f.pending[end:]
			continue
		}
		if f.dropped == 0 && f.modelName != "" {
			logger.Get().Warnw("R1124: reserved SPECIAL marker filtered from model output",
				"model", f.modelName, "marker", marker)
		}
		f.dropped++
		out.WriteString(f.pending[:start])
		f.pending = f.pending[end:]
	}
	if hold := f.partialSuffixLen(); hold > 0 {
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

// nextDropCandidate finds the earliest removable token/placeholder in pending.
// For equal starts the longest match wins (a short special token must not cut a
// longer one).
func (f *specialMarkerFilter) nextDropCandidate() (start, end int, marker string, placeholder, ok bool) {
	start, end = -1, -1
	for _, tok := range f.dropTokens {
		idx := strings.Index(f.pending, tok)
		if idx < 0 {
			continue
		}
		tokEnd := idx + len(tok)
		if start < 0 || idx < start || (idx == start && tokEnd > end) {
			start, end = idx, tokEnd
			marker = tok
			placeholder = false
			ok = true
		}
	}
	if loc := specialMarkerPattern.FindStringIndex(f.pending); loc != nil {
		if start < 0 || loc[0] < start || (loc[0] == start && loc[1] > end) {
			start, end = loc[0], loc[1]
			marker = f.pending[loc[0]:loc[1]]
			placeholder = true
			ok = true
		}
	}
	return start, end, marker, placeholder, ok
}

// partialSuffixLen — длина самого длинного суффикса, который ещё может стать
// отбрасываемым токеном или <SPECIAL_n> после следующего чанка.
func (f *specialMarkerFilter) partialSuffixLen() int {
	best := specialMarkerPartialSuffixLen(f.pending)
	for _, tok := range f.dropTokens {
		max := len(tok) - 1
		if max > len(f.pending) {
			max = len(f.pending)
		}
		for l := max; l > best; l-- {
			if strings.HasSuffix(f.pending, tok[:l]) {
				best = l
				break
			}
		}
	}
	return best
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
