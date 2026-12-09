// handlers_model_share.go — R89 (2026-10-08): перенос модели МЕЖДУ бэкендами.
//
// ЗАЧЕМ. В кластере несколько машин, и модель часто лежит только на одной.
// «Расшарить» её на другую до сих пор можно было лишь повторной загрузкой из
// HuggingFace: интернет, HF-токен, время и риск получить другую ревизию файла.
// Теперь источник отдаёт ровно тот файл, что лежит у него на диске, а приёмник
// сохраняет его — балансер стримит поток между ними (internal/balancer/model_share.go).
//
// КОНТРАКТ (симметричен паре в sdworker, см. cmd/sdworker/handlers_model_share.go):
//
//	GET  /api/models/export?name=<filename|alias>
//	     поток файла; заголовки Content-Length, X-Model-Filename, X-Model-SizeBytes.
//	     Поддерживается HEAD (балансер спрашивает размер перед копированием).
//	POST /api/models/import?filename=<file.gguf>[&size=<bytes>][&sha256=<hex>][&overwrite=1]
//	     тело — сырые байты; пишем во временный файл и переименовываем (атомарно).
//
// ПОЧЕМУ БЕЗ ХЕША ПО УМОЛЧАНИЮ: хеш считается потоком при импорте, но источник
// обязан его посчитать, а это второе чтение 10-30 ГБ. Поэтому sha256 — опция
// вызывающего (балансер передаёт, если источник его сообщил), а обязательной
// проверкой остаётся размер.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// exportablePart — одна часть модели на диске (R868, split GGUF).
//
// Path наружу не отдаётся: он нужен только экспорту, а манифест описывает
// состав именами/размерами (по нему балансер и приёмник сверяют перенос).
type exportablePart struct {
	Path  string `json:"-"`
	Name  string `json:"name"`
	Size  int64  `json:"sizeBytes"`
	Index int    `json:"index"`
}

// exportableModel — что именно отдаём: имя, путь, размер и состав частей.
type exportableModel struct {
	Filename string
	Path     string
	Parts    []exportablePart
	Size     int64
	Split    bool
	Complete bool
}

// splitExportParts — части split-модели по порядку номеров.
//
// meta.SplitPartPaths отсортирован лексикографически; номера частей берём из
// имён (llama-gguf-split пишет -0000N-of-0000M.gguf), иначе порядок был бы
// «строковым» (часть 10 перед частью 9). Отсутствующий файл не выдумываем:
// вызывающий получит неполный список, а Complete=false покажет причину.
func splitExportParts(meta *cppbackend.GGUFModelMeta) ([]exportablePart, int64) {
	if meta == nil {
		return nil, 0
	}
	parts := make([]exportablePart, 0, len(meta.SplitPartPaths))
	var total int64
	for _, p := range meta.SplitPartPaths {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		name := filepath.Base(p)
		idx := 0
		if _, n, _, ok := cppbackend.SplitGGUFPart(name); ok {
			idx = n
		}
		parts = append(parts, exportablePart{
			Path: p, Name: name, Size: fi.Size(), Index: idx,
		})
		total += fi.Size()
	}
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].Index == parts[j].Index {
			return parts[i].Name < parts[j].Name
		}
		return parts[i].Index < parts[j].Index
	})
	return parts, total
}

// resolveExportableModel — найти модель по имени (файл, имя без .gguf или алиас).
//
// Возвращает ошибку с человеческим текстом: балансер показывает её оператору
// в статусе задания на перенос, поэтому «model not found» мало — нужен список
// известных имён.
func resolveExportableModel(mm *cppbackend.ModelManager, name string) (exportableModel, error) {
	if mm == nil {
		return exportableModel{}, fmt.Errorf("model manager is not available")
	}
	want := strings.TrimSpace(name)
	if want == "" {
		return exportableModel{}, fmt.Errorf("name is required")
	}
	base := filepath.Base(want)
	// 1) Точное имя файла среди просканированных моделей.
	for _, m := range mm.ListModels() {
		if m.Filename == base || m.Filename == base+".gguf" ||
			strings.TrimSuffix(m.Filename, ".gguf") == strings.TrimSuffix(base, ".gguf") {
			exp := exportableModel{
				Filename: m.Filename, Path: m.Path, Size: m.SizeBytes,
				Complete: true,
			}
			// R868: split-модель — это НЕСКОЛЬКО файлов. Экспорт одной первой
			// части давал на приёмнике неполную модель, которая не грузится,
			// поэтому состав обязан быть явным.
			if m.SplitParts > 1 && len(m.SplitPartPaths) > 0 {
				parts, total := splitExportParts(&m)
				exp.Split = true
				exp.Parts = parts
				exp.Complete = m.SplitComplete && len(parts) == m.SplitParts
				if total > 0 {
					exp.Size = total
				}
			}
			return exp, nil
		}
	}
	// 2) Алиас (<name>.gguf.json) — отдаём его файл-источник.
	for _, a := range mm.ListAliases() {
		if a.Name == base || a.Name == strings.TrimSuffix(base, ".gguf") {
			if !a.SourceExists {
				return exportableModel{}, fmt.Errorf("alias %q points to a missing file %q", a.Name, a.Source)
			}
			size := a.SourceSizeBytes
			if fi, err := os.Stat(a.SourcePath); err == nil {
				size = fi.Size()
			}
			return exportableModel{
				Filename: filepath.Base(a.SourcePath), Path: a.SourcePath,
				Size: size, Complete: true,
			}, nil
		}
	}
	return exportableModel{}, fmt.Errorf("model %q not found on this worker (known: %s)",
		want, strings.Join(knownModelNames(mm), ", "))
}

// handleExportManifest — GET/HEAD /api/models/export/manifest?name=...
//
// R868: балансеру нужен состав ДО первого байта. HEAD экспорта одного файла
// для split-модели говорил только про первую часть (и врал о «полном размере»),
// а по имени части нельзя восстановить список остальных. Манифест отдаёт
// части, их размеры и признак полноты набора — балансер отказывается начинать
// перенос неполной модели и качает части по одной.
func handleExportManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "use GET or HEAD")
		return
	}
	mm := backend.ModelManager()
	if mm == nil {
		writeError(w, http.StatusServiceUnavailable, "model manager is not available")
		return
	}
	exp, err := resolveExportableModel(mm, r.URL.Query().Get("name"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": err.Error(), "code": "model_not_found",
			"hint": i18n.T("cppworker.model_share.hint_list_files"),
		})
		return
	}
	parts := exp.Parts
	if len(parts) == 0 {
		parts = []exportablePart{{Name: filepath.Base(exp.Path), Size: exp.Size, Index: 1}}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"name":       filepath.Base(exp.Path),
		"model":      exp.Filename,
		"split":      exp.Split,
		"complete":   exp.Complete,
		"fileCount":  len(parts),
		"totalBytes": exp.Size,
		"parts":      parts,
	})
}

// knownModelNames — короткий список имён для сообщений об ошибке.
func knownModelNames(mm *cppbackend.ModelManager) []string {
	models := mm.ListModels()
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.Filename)
		if len(out) >= 10 {
			break
		}
	}
	if len(out) == 0 {
		return []string{i18n.T("cppworker.model_share.no_models")}
	}
	return out
}

// handleExportModel — GET/HEAD /api/models/export.
func handleExportModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "use GET or HEAD")
		return
	}
	mm := backend.ModelManager()
	if mm == nil {
		writeError(w, http.StatusServiceUnavailable, "model manager is not available")
		return
	}
	exp, err := resolveExportableModel(mm, r.URL.Query().Get("name"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": err.Error(), "code": "model_not_found",
			"hint": i18n.T("cppworker.model_share.hint_list_files"),
		})
		return
	}
	// R868: у split-модели нет одного «файла модели». Отдавать молча первую
	// часть нельзя: приёмник получал неполный набор, который llama.cpp не
	// грузит, а отчёт «перенос завершён» оставался зелёным. Часть выбирается
	// явно (`part=1..N`), а состав перечисляет /api/models/export/manifest.
	partPath := exp.Path
	partName := filepath.Base(exp.Path)
	partSize := exp.Size
	partIndex, partTotal := 0, 0
	if exp.Split {
		raw := strings.TrimSpace(r.URL.Query().Get("part"))
		if raw == "" {
			writeJSON(w, http.StatusConflict, map[string]interface{}{
				"error": fmt.Sprintf("model %q is split into %d files: pass part=1..%d",
					exp.Filename, len(exp.Parts), len(exp.Parts)),
				"code":      "split_model_requires_part",
				"parts":     len(exp.Parts),
				"fileCount": len(exp.Parts),
				"hint":      i18n.T("cppworker.model_share.hint_split_parts"),
			})
			return
		}
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 1 || n > len(exp.Parts) {
			writeJSON(w, http.StatusNotFound, map[string]interface{}{
				"error": fmt.Sprintf("part %q is out of range 1..%d", raw, len(exp.Parts)),
				"code":  "invalid_part", "parts": len(exp.Parts),
			})
			return
		}
		p := exp.Parts[n-1]
		partPath, partName, partSize = p.Path, p.Name, p.Size
		partIndex, partTotal = n, len(exp.Parts)
	} else if strings.TrimSpace(r.URL.Query().Get("part")) != "" {
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": "this model is a single file: no parts to select",
			"code":  "invalid_part", "parts": 1,
		})
		return
	}
	// Модель обязана лежать ВНУТРИ каталога моделей: имя приходит извне, и без
	// проверки «../../etc/passwd» уехало бы на другой узел.
	if !pathInsideDir(mm.GetModelsDir(), partPath) {
		writeJSON(w, http.StatusForbidden, map[string]interface{}{
			"error": "model path escapes the models directory",
			"code":  "path_outside_models_dir", "path": partPath,
		})
		return
	}
	f, err := os.Open(partPath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": "cannot open model file: " + err.Error(), "code": "model_not_found",
		})
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot stat model file: "+err.Error())
		return
	}
	if partSize <= 0 {
		partSize = fi.Size()
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Model-Filename", partName)
	w.Header().Set("X-Model-SizeBytes", strconv.FormatInt(fi.Size(), 10))
	if partTotal > 0 {
		w.Header().Set("X-Model-Part", strconv.Itoa(partIndex))
		w.Header().Set("X-Model-Parts", strconv.Itoa(partTotal))
	}
	// ServeContent сам ставит Content-Length, понимает Range и корректно
	// обрабатывает HEAD — то, чем балансер спрашивает размер перед копированием.
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

// handleImportModel — POST /api/models/import.
func handleImportModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	// R304 (2026-10-30): импорт — это создание ЛОКАЛЬНОЙ КОПИИ модели (файл на
	// диске донора), поэтому запрет тот же, что у загрузки в память.
	//
	// ЗАЧЕМ. Балансер при переносе модели сам выбирает приёмник, и приёмником
	// может оказаться донор: файл лёг бы на диск машины, у которой по роли нет
	// своих моделей вообще. Дальше это заканчивалось бы ровно тем, от чего
	// защищает R304 — попыткой поднять копию на доноре (или загадкой «откуда на
	// доноре файл»). Отказ виден сразу и с причиной, а не после 20 ГБ трафика.
	if donorLoadGuard(w) {
		return
	}
	mm := backend.ModelManager()
	if mm == nil {
		writeError(w, http.StatusServiceUnavailable, "model manager is not available")
		return
	}
	q := r.URL.Query()
	rawFilename := strings.TrimSpace(q.Get("filename"))
	filename := filepath.Base(rawFilename)
	if filename == "" || filename == "." || filename == string(filepath.Separator) {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "filename is required", "code": "filename_required",
		})
		return
	}
	// Балансер всегда передаёт простое имя файла. Если пришёл путь — это либо
	// ошибка клиента, либо попытка записать вне каталога моделей; в обоих случаях
	// честнее отказать, чем молча переименовать файл в basename.
	if rawFilename != filename || strings.ContainsAny(rawFilename, `/\`) {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "filename must be a plain file name (no path separators)", "code": "invalid_filename",
			"hint": i18n.T("cppworker.model_share.hint_plain_name"),
		})
		return
	}
	if !strings.HasSuffix(strings.ToLower(filename), ".gguf") {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "only .gguf files can be imported", "code": "invalid_filename",
			"hint": i18n.T("cppworker.model_share.hint_gguf_only"),
		})
		return
	}
	dir := mm.GetModelsDir()
	if dir == "" {
		writeError(w, http.StatusServiceUnavailable, "models directory is not configured")
		return
	}
	final := filepath.Join(dir, filename)
	overwrite := q.Get("overwrite") == "1" || strings.EqualFold(q.Get("overwrite"), "true")
	if _, err := os.Stat(final); err == nil && !overwrite {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error": fmt.Sprintf("model %q already exists on this worker", filename),
			"code":  "model_exists",
			"hint":  i18n.T("cppworker.model_share.hint_overwrite"),
		})
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot create models dir: "+err.Error())
		return
	}

	// .importing-<file> вместо .part: понятное имя для оператора и не конфликтует
	// с .download HF-слоя (тот resume-able, этот — недоимпортированный).
	tmp := final + ".importing"
	out, err := os.Create(tmp)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot create temp file: "+err.Error())
		return
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), r.Body)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "incomplete upload: " + copyErr.Error(), "code": "import_incomplete",
			"received": n,
		})
		return
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		writeError(w, http.StatusInternalServerError, "cannot flush temp file: "+closeErr.Error())
		return
	}

	if want := strings.TrimSpace(q.Get("size")); want != "" {
		if expected, err := strconv.ParseInt(want, 10, 64); err == nil && expected != n {
			_ = os.Remove(tmp)
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"error": fmt.Sprintf("size mismatch: got %d bytes, want %d", n, expected),
				"code":  "size_mismatch", "received": n, "expected": expected,
				"hint": i18n.T("cppworker.model_share.hint_size_mismatch"),
			})
			return
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if want := strings.ToLower(strings.TrimSpace(q.Get("sha256"))); want != "" && want != sum {
		_ = os.Remove(tmp)
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": i18n.T("cppworker.model_share.sha256_mismatch"), "code": "sha256_mismatch",
			"received": sum, "expected": want,
		})
		return
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		writeError(w, http.StatusInternalServerError, "cannot move into place: "+err.Error())
		return
	}

	// Инвентарь моделей сканируется отдельно от файловой системы: без рескана
	// импортированный файл не появился бы в /api/models/files до рестарта.
	if _, err := mm.ScanModels(); err != nil {
		logger.Get().Warnw("model import: rescan failed (file is on disk)",
			"file", filename, "error", err)
	}
	logger.Get().Infow("model imported from another backend",
		"file", filename, "size_bytes", n, "sha256", sum)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"filename":  filename,
		"path":      final,
		"sizeBytes": n,
		"sha256":    sum,
	})
}

// pathInsideDir — true, если path лежит внутри dir (защита от «..» в имени).
func pathInsideDir(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	absDir, err1 := filepath.Abs(dir)
	absPath, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
