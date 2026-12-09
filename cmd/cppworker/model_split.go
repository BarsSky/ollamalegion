// model_split.go — работа с split GGUF на уровне HTTP-обработчиков.
//
// llama.cpp принимает только первую часть split-модели. Сканер в
// internal/cppbackend уже сводит части в одну запись, поэтому здесь остаются
// нормализация входного пути, суммарный размер для прогресса и удаление всех
// частей.
package main

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
)

// splitPartsOnDisk — части split-модели по пути любой части. Нужен, когда файл
// положили только что, а фоновый ScanModels ещё не успел обновить инвентарь.
func splitPartsOnDisk(modelPath string) []string {
	base, _, total, ok := cppbackend.SplitGGUFPart(filepath.Base(modelPath))
	if !ok || total < 2 {
		return nil
	}
	dir := filepath.Dir(modelPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	paths := make([]string, 0, total)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, _, t, ok := cppbackend.SplitGGUFPart(e.Name())
		if !ok || b != base || t != total {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	sort.Strings(paths)
	return paths
}

// handleDeleteModel — удаление .gguf файла с диска (DELETE /api/models/delete, /api/delete).
func handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "use POST or DELETE")
		return
	}

	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		var req struct {
			Name string `json:"name"`
		}
		if err := decodeJSONRequest(r, &req, 0); err == nil {
			name = strings.TrimSpace(req.Name)
		}
	}
	if name == "" {
		writeError(w, http.StatusBadRequest, "name is required (JSON body or ?name= query param)")
		return
	}

	filename := name
	if !strings.HasSuffix(strings.ToLower(filename), ".gguf") {
		filename = filename + ".gguf"
	}

	mm := backend.ModelManager()
	if mm == nil {
		writeError(w, http.StatusServiceUnavailable, "model manager not available")
		return
	}

	// R66d (2026-09-23): удаление алиаса (<name>.gguf.json) удаляет ТОЛЬКО сам
	// алиас, а не файл-источник. Это отдельная ветка намеренно: иначе (если
	// когда-нибудь delete начнёт ходить через resolveModelPath, который умеет
	// резолвить алиасы) удаление алиаса снесло бы сам .gguf модели.
	if alias, isAlias := mm.AliasByName(name); isAlias {
		logger.Get().Infow("delete: removing model alias (source file is kept)",
			"alias", alias.Name, "source", alias.Source, "alias_path", alias.AliasPath)
		if err := os.Remove(alias.AliasPath); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to delete alias: "+err.Error())
			return
		}
		if _, scanErr := mm.ScanModels(); scanErr != nil {
			logger.Get().Warnw("delete: rescan after alias removal failed", "error", scanErr)
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": "deleted", "name": alias.Name, "alias": true, "source": alias.Source,
		})
		return
	}

	modelPath, err := mm.FindModelByPath(filename)
	if err != nil && cppbackend.IsSplitGGUF(filename) {
		// Части могли появиться после последнего фонового скана.
		if _, scanErr := mm.ScanModels(); scanErr == nil {
			modelPath, err = mm.FindModelByPath(filename)
		}
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "model not found: "+err.Error())
		return
	}

	modelName := strings.TrimSuffix(cppbackend.CanonicalGGUFFilename(filepath.Base(modelPath)), ".gguf")
	if _, getErr := backend.GetModel(modelName); getErr == nil {
		logger.Get().Infow("delete: unloading model from memory before file removal", "name", modelName)
		if unloadErr := backend.UnloadModel(modelName); unloadErr != nil {
			logger.Get().Warnw("delete: unload before delete failed", "name", modelName, "error", unloadErr)
		}
	}

	// R860: split-модель удаляем всеми частями. Иначе после delete оставался
	// непригодный хвост -00002-of-..., и модель снова появлялась в инвентаре.
	deletePaths := modelDeletePaths(mm, modelName, modelPath)
	removed, removeErr := removeModelFiles(modelName, deletePaths)
	if removeErr != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete model: "+removeErr.Error())
		return
	}
	if removed == 0 {
		writeError(w, http.StatusNotFound, "model file does not exist: "+modelPath)
		return
	}

	if _, scanErr := mm.ScanModels(); scanErr != nil {
		logger.Get().Warnw("delete: model rescan failed", "error", scanErr)
	}

	logger.Get().Infow("model deleted", "name", modelName, "path", modelPath)
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "deleted", "name": modelName, "filename": filepath.Base(modelPath),
	})
}

// normalizeSplitModelPath — R860: любой shard split GGUF -> первая часть.
// llama.cpp принимает только первый файл, но оператор/балансер может прислать
// путь ко второму; молча отдавать его в загрузчик нельзя.
func normalizeSplitModelPath(modelPath string) string {
	if modelPath == "" || backend == nil {
		return modelPath
	}
	mm := backend.ModelManager()
	if mm == nil {
		return modelPath
	}
	meta, err := mm.GetModelMeta(filepath.Base(modelPath))
	if err == nil && meta != nil && meta.Path != "" && len(meta.SplitPartPaths) > 0 {
		return meta.Path
	}
	// Инвентарь мог ещё не увидеть только что скопированные части.
	if parts := splitPartsOnDisk(modelPath); len(parts) > 0 {
		return parts[0]
	}
	return modelPath
}

// modelSizeBytesForProgress — размер для прогресса/ETA. У split GGUF это сумма
// частей, а не первый shard: os.Stat(first) даёт только 1/N файла.
func modelSizeBytesForProgress(modelPath string) int64 {
	var size int64
	if fi, err := os.Stat(modelPath); err == nil {
		size = fi.Size()
	}
	if backend == nil {
		return size
	}
	mm := backend.ModelManager()
	if mm == nil {
		return size
	}
	meta, err := mm.GetModelMeta(filepath.Base(modelPath))
	if err == nil && meta != nil && meta.SizeBytes > size {
		return meta.SizeBytes
	}
	// Инвентарь мог ещё не увидеть части: считаем по файлам на диске.
	if parts := splitPartsOnDisk(modelPath); len(parts) > 0 {
		var total int64
		for _, p := range parts {
			if fi, statErr := os.Stat(p); statErr == nil {
				total += fi.Size()
			}
		}
		return total
	}
	return size
}

// modelDeletePaths — все файлы логической модели. Для split-модели это все
// части, иначе один path.
func modelDeletePaths(mm *cppbackend.ModelManager, modelName, modelPath string) []string {
	if mm != nil {
		if meta, err := mm.GetModelMeta(modelName); err == nil && meta != nil {
			if paths := meta.SplitPaths(); len(paths) > 0 {
				return paths
			}
		}
	}
	if parts := splitPartsOnDisk(modelPath); len(parts) > 0 {
		return parts
	}
	return []string{modelPath}
}

// removeModelFiles удаляет файлы модели и возвращает число реально удалённых.
// Отсутствующая часть split-модели не ошибка: набор мог быть неполным.
func removeModelFiles(modelName string, paths []string) (int, error) {
	removed := 0
	for _, p := range paths {
		logger.Get().Infow("deleting model file", "name", modelName, "path", p)
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return removed, err
		}
		removed++
	}
	return removed, nil
}
