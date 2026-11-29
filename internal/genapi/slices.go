package genapi

// slices.go — R807 (2026-11-29): срезы файлов прогона (лог и журнал прогресса).
//
// ЖИВАЯ ПРЕТЕНЗИЯ. На странице «Обучение» был только процент: «как идёт
// обучение» и «на чём оно упало» выяснялось через `docker exec … tail`, а
// loss/tok_s по шагам лежали в progress.jsonl и не были видны вообще.
//
// ЧТО ДЕЛАЕМ. Две ручки рядом с карточкой задания:
//
//	GET {prefix}/jobs/{id}/log?tail=N       — хвост train.log
//	GET {prefix}/jobs/{id}/progress?tail=N  — хвост progress.jsonl (строки JSON)
//
// ПОЧЕМУ ХУК, А НЕ ПУТЬ ВНУТРИ. genapi общий у медиа-воркера и тренера; раскладка
// каталогов у них разная. Воркер передаёт функцию «где файл задания», а не путь.
// nil-хук = срез недоступен (медиа), и это честный 404, а не пустой ответ.
//
// ГРАНИЦЫ. Читаем хвост ограниченного размера (maxSliceBytes) и не больше
// maxSliceLines строк: это диагностика для человека, а не выгрузка файла.

import (
	"bytes"
	"net/http"
	"os"
	"strconv"
	"strings"
)

const (
	// maxSliceBytes — сколько хвоста файла читаем максимум.
	maxSliceBytes = 256 * 1024
	// maxSliceLines — предел строк в ответе.
	maxSliceLines = 1000
	// defaultSliceLines — сколько строк отдаём без ?tail=.
	defaultSliceLines = 200
)

// handleJobSlice — общий обработчик срезов лога/прогресса.
func (h *handler) handleJobSlice(w http.ResponseWriter, r *http.Request, id string, pathFn func(string) string) {
	id = strings.Trim(id, "/")
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "not_found", "нужен /jobs/{id}/log или /jobs/{id}/progress")
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
		return
	}
	// Карточка задания — источник правды о существовании id: не отдаём файлы по
	// произвольной строке (после вычистки истории карточки нет — и среза тоже).
	if _, ok := h.cfg.Store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "job_not_found", "задание не найдено")
		return
	}
	if pathFn == nil {
		writeError(w, http.StatusNotFound, "slice_unavailable", "у этого воркера нет файла прогона")
		return
	}

	limit := defaultSliceLines
	if v := strings.TrimSpace(r.URL.Query().Get("tail")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxSliceLines {
		limit = maxSliceLines
	}

	text, truncated, err := tailText(pathFn(id), limit)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "slice_missing", "файл прогона ещё не создан")
			return
		}
		writeError(w, http.StatusInternalServerError, "slice_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job":       id,
		"limit":     limit,
		"lines":     strings.Count(strings.TrimSuffix(text, "\n"), "\n") + boolToInt(text != ""),
		"truncated": truncated,
		"text":      text,
	})
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// tailText — последние limit строк файла (и признак «раньше было обрезано»).
func tailText(path string, limit int) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	offset := info.Size() - maxSliceBytes
	truncated := false
	if offset > 0 {
		truncated = true
	} else {
		offset = 0
	}
	if _, err := f.Seek(offset, 0); err != nil {
		return "", false, err
	}
	raw := make([]byte, info.Size()-offset)
	if _, err := f.Read(raw); err != nil {
		return "", false, err
	}
	lines := bytes.Split(raw, []byte("\n"))
	if offset > 0 && len(lines) > 0 {
		// Первая строка почти наверняка разрезана смещением — выбрасываем.
		lines = lines[1:]
	}
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > limit {
		truncated = true
		lines = lines[len(lines)-limit:]
	}
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		out = append(out, string(ln))
	}
	text := strings.Join(out, "\n")
	if text != "" {
		text += "\n"
	}
	return text, truncated, nil
}
