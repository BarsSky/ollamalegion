// split_gguf.go — R860 (2026-12-06): split GGUF (model-00001-of-00002.gguf).
//
// llama.cpp умеет собирать split-модель: достаточно дать ПУТЬ К ПЕРВОМУ файлу,
// дальше загрузчик читает <arch>.split.count и находит остальные части рядом
// (src/llama-model-loader.cpp: llama_get_list_splits). Проблема была не в
// llama.cpp, а в инвентаре cppworker: каждый shard выглядел отдельной моделью,
// резолвер мог открыть второй файл («model must be loaded with the first
// split»), а имя/размер/профиль считались по одному куску.
//
// Здесь только группировка имён; загрузку shard'ов делает llama.cpp.
package cppbackend

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// splitPartRe — суффикс, который пишет llama-gguf-split:
// "<base>-00001-of-00002.gguf". Пять цифр — формат llama.cpp.
var splitPartRe = regexp.MustCompile(`(?i)^(.*)-([0-9]{5})-of-([0-9]{5})\.gguf$`)

// SplitGGUFPart разбирает имя split-файла. ok=false для обычного .gguf.
func SplitGGUFPart(name string) (base string, part, total int, ok bool) {
	baseName := filepath.Base(strings.TrimSpace(name))
	m := splitPartRe.FindStringSubmatch(baseName)
	if m == nil {
		return "", 0, 0, false
	}
	part, err1 := strconv.Atoi(m[2])
	total, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || part < 1 || total < 2 || part > total {
		return "", 0, 0, false
	}
	base = m[1]
	// llama-gguf-split, если OUTPUT уже с .gguf, пишет
	// "<out>.gguf-00001-of-00003.gguf" (второй .gguf в имени). Не добавляем
	// третий: канонический владелец — "split-test.gguf".
	if !strings.HasSuffix(strings.ToLower(base), ".gguf") {
		base += ".gguf"
	}
	return base, part, total, true
}

// CanonicalGGUFFilename — базовое имя модели: для split-файла это общий
// префикс без -0000N-of-0000M, для обычного — basename как есть.
func CanonicalGGUFFilename(name string) string {
	baseName := filepath.Base(strings.TrimSpace(name))
	if base, _, _, ok := SplitGGUFPart(baseName); ok {
		return base
	}
	// Имя без .gguf тоже может быть shard'ом: "...-00002-of-00002".
	if !strings.HasSuffix(strings.ToLower(baseName), ".gguf") {
		if base, _, _, ok := SplitGGUFPart(baseName + ".gguf"); ok {
			return base
		}
	}
	return baseName
}

// IsSplitGGUF — является ли имя частью split-модели.
func IsSplitGGUF(name string) bool {
	_, _, _, ok := SplitGGUFPart(name)
	return ok
}

// mergeSplitGGUFModels собирает shards в одну запись инвентаря.
//
// Path указывает на первую часть (именно её требует llama.cpp),
// SizeBytes — сумма размеров всех найденных частей, SplitPartPaths — все
// части для удаления/диагностики. Неполный набор остаётся видимым, но
// SplitComplete=false: загрузчик всё равно откажет, а оператор увидит причину.
func mergeSplitGGUFModels(files map[string]*GGUFModelMeta) map[string]*GGUFModelMeta {
	if len(files) == 0 {
		return files
	}

	groups := make(map[string][]*GGUFModelMeta)
	out := make(map[string]*GGUFModelMeta, len(files))
	for name, meta := range files {
		if meta == nil {
			continue
		}
		base, _, _, ok := SplitGGUFPart(name)
		if !ok {
			out[name] = meta
			continue
		}
		groups[base] = append(groups[base], meta)
		out[base] = nil // место занято; заполним ниже
	}

	for base, parts := range groups {
		sort.Slice(parts, func(i, j int) bool {
			_, pi, _, _ := SplitGGUFPart(parts[i].Filename)
			_, pj, _, _ := SplitGGUFPart(parts[j].Filename)
			return pi < pj
		})

		total := 0
		var size int64
		var modified = parts[0].ModifiedAt
		var firstPath string
		paths := make([]string, 0, len(parts))
		complete := true
		have := make(map[int]bool, len(parts))
		for _, p := range parts {
			_, idx, n, _ := SplitGGUFPart(p.Filename)
			if n > total {
				total = n
			}
			if idx == 1 {
				firstPath = p.Path
			}
			have[idx] = true
			size += p.SizeBytes
			if p.ModifiedAt.After(modified) {
				modified = p.ModifiedAt
			}
			paths = append(paths, p.Path)
		}
		for i := 1; i <= total; i++ {
			if !have[i] {
				complete = false
			}
		}
		if firstPath == "" {
			// Первой части нет: отдаём любую, чтобы ошибка была про неполный
			// набор, а не «файла нет».
			firstPath = parts[0].Path
		}
		sort.Strings(paths)
		// Начните с метаданных первого shard: имя/размер/список частей
		// заменяем ниже, а геометрия (NLayers/NHeads/NKvHeads/KeyLength/
		// recurrent_layers/QSA) остаётся. Раньше новый struct обнулял её,
		// и каталог/API до ленивого GetModelMeta видел split-модель без
		// геометрии (живой симптом R900 «no nLayers geometry» для Qwen4).
		merged := *parts[0]
		merged.Filename = base
		merged.Path = firstPath
		merged.SizeBytes = size
		merged.ModifiedAt = modified
		merged.SplitParts = total
		merged.SplitPartsPresent = len(parts)
		merged.SplitComplete = complete
		merged.SplitPartPaths = paths
		out[base] = &merged
	}
	return out
}

// SplitPaths — все части модели (для удаления/диагностики). Для обычной
// модели — один путь. Не блокирует менеджер: вызывающий сам берёт снимок.
func (m *GGUFModelMeta) SplitPaths() []string {
	if m == nil {
		return nil
	}
	if len(m.SplitPartPaths) > 0 {
		return append([]string(nil), m.SplitPartPaths...)
	}
	if m.Path == "" {
		return nil
	}
	return []string{m.Path}
}

// SplitDescription — короткая причина для логов/ошибок.
func (m *GGUFModelMeta) SplitDescription() string {
	if m == nil || m.SplitParts <= 1 {
		return ""
	}
	return fmt.Sprintf("split parts %d/%d (complete=%v)", m.SplitPartsPresent, m.SplitParts, m.SplitComplete)
}
