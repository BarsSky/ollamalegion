package unimate

// names.go — безопасные имена артефактов (R903).
//
// Имя артефакта = <assetName>-<slug-промпта>[-repN].<ext>. Тот же алгоритм
// повторён в tools/mock-unimate-engine и tools/unimate-bridge, поэтому
// реальный движок и моки дают одинаково предсказуемые имена. Промпт не
// логируется; в имя попадают только его первые слова.

import (
	"fmt"
	"regexp"
	"strings"
)

var slugWordRe = regexp.MustCompile(`[a-z0-9]+`)

// PromptSlug — слова промпта в нижнем регистре через дефис. Ведущие
// «an object» отбрасываются: промпты UniMate пишутся как «An object <действие>.»,
// и в имени файла хочется видеть действие. Берётся не больше 4 слов / 48 симв.
func PromptSlug(prompt string) string {
	words := slugWordRe.FindAllString(strings.ToLower(prompt), -1)
	if len(words) >= 2 && (words[0] == "an" || words[0] == "a") && words[1] == "object" {
		words = words[2:]
	}
	if len(words) > 4 {
		words = words[:4]
	}
	slug := strings.Join(words, "-")
	if len(slug) > 48 {
		slug = strings.Trim(slug[:48], "-")
	}
	if slug == "" {
		slug = "animation"
	}
	return slug
}

// SafeName — имя файла/рига только из [A-Za-z0-9._-], без пути.
func SafeName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	return out
}

// ArtifactBase — базовое имя без расширения.
func ArtifactBase(assetName, prompt string, rep, numReps int) string {
	base := SafeName(assetName)
	if base == "" {
		base = "asset"
	}
	base += "-" + PromptSlug(prompt)
	if numReps > 1 {
		base += fmt.Sprintf("-rep%d", rep+1)
	}
	return base
}
