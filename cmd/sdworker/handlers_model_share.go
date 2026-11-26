// handlers_model_share.go — R89 (2026-10-08): перенос image-bundle МЕЖДУ воркерами.
//
// ЗАЧЕМ. Bundle — это КАТАЛОГ с несколькими файлами (diffusion + vae +
// text encoders + profile.json), суммарно 13-15 ГБ. Второй машине его до сих пор
// можно было получить только повторной загрузкой из HuggingFace: интернет,
// HF-токен, время и риск другой ревизии. Теперь источник отдаёт каталог как tar,
// приёмник распаковывает его и перерегистрирует модель — балансер стримит поток
// между ними (internal/balancer/model_share.go).
//
// КОНТРАКТ (симметричен паре в cppworker, см. cmd/cppworker/handlers_model_share.go):
//
//	GET  /api/image/models/export?name=<bundle>
//	     поток tar; заголовки X-Bundle-Name, X-Bundle-Bytes (сумма ПАЛИТРЫ файлов),
//	     X-Bundle-FileCount. Content-Length НЕ ставим: tar-поток формируется на
//	     ходу, а врать про длину нельзя (см. import: целостность проверяется по
//	     фактическим байтам файлов, а не по байтам tar).
//	POST /api/image/models/import?name=<bundle>[&bytes=<payload>][&files=<n>][&overwrite=1]
//	     тело — tar; распаковываем во временный каталог и переименовываем.
package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// bundleEntry — файл bundle'а: имя (относительный путь внутри bundle), размер и
// путь на диске.
//
// R759 (2026-11-25): ИМЯ — ОТНОСИТЕЛЬНЫЙ ПУТЬ, а не basename.
//
// ЖИВАЯ ЖАЛОБА: «не копируется полностью все файлы группы для модели image,
// когда делается перенос». Причина была здесь: каталог bundle читался ОДНИМ
// уровнем (`os.ReadDir` + `e.IsDir() → continue`), поэтому файлы во вложенных
// каталогах (например `split_files/diffusion_x.safetensors`, `text_encoders/…`)
// молча не попадали в tar, а перенос отчитывался успехом. Приёмник получал
// bundle без части файлов — вердикт совместимости потом честно говорил «не
// хватает ролей», но причина была в копировании.
type bundleEntry struct {
	Name string
	Path string
	Size int64
}

// bundleSkipLog — что именно не поехало и почему (для лога и ответа).
//
// «Все файлы» должно быть определимым: скрытые КАТАЛОГИ (`.cache` — служебный
// каталог загрузчика: замки и метаданные) не переносятся осознанно, и об этом
// пишется строка, а не молчание.
type bundleSkipLog struct {
	HiddenDirs []string
	Symlinks   []string
	Unreadable []string
}

// resolveExportableBundle — каталог bundle'а по имени модели + РЕКУРСИВНЫЙ
// список файлов.
//
// Имя приходит извне, поэтому путь строится ТОЛЬКО от каталога моделей и
// проверяется на выход за его пределы (никаких «..»).
func (a *App) resolveExportableBundle(name string) (string, []bundleEntry, int64, *bundleSkipLog, error) {
	modelsDir := strings.TrimSpace(a.svc.Config.ModelsDir)
	if modelsDir == "" {
		return "", nil, 0, nil, fmt.Errorf("models directory is not configured")
	}
	clean := filepath.Base(strings.TrimSpace(name))
	if clean == "" || clean == "." || clean == string(filepath.Separator) {
		return "", nil, 0, nil, fmt.Errorf("name is required")
	}
	dir := filepath.Join(modelsDir, clean)
	if !pathInsideDir(modelsDir, dir) {
		return "", nil, 0, nil, fmt.Errorf("bundle name escapes the models directory")
	}
	if st, statErr := os.Stat(dir); statErr != nil {
		if os.IsNotExist(statErr) {
			return "", nil, 0, nil, fmt.Errorf("bundle %q not found on this worker (known: %s)",
				clean, strings.Join(a.svc.Registry.Names(), ", "))
		}
		return "", nil, 0, nil, fmt.Errorf("cannot read bundle %q: %v", clean, statErr)
	} else if !st.IsDir() {
		return "", nil, 0, nil, fmt.Errorf("bundle %q is not a directory", clean)
	}

	var files []bundleEntry
	var total int64
	skipped := &bundleSkipLog{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			skipped.Unreadable = append(skipped.Unreadable, path)
			return nil
		}
		if path == dir {
			return nil
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel) // в tar пути всегда через «/»
		if d.IsDir() {
			// Скрытые каталоги — служебные (`.cache` загрузчика). Пропускаем
			// целиком и НАЗЫВАЕМ в логе: молчаливый пропуск и был причиной
			// «скопировалось не всё».
			if strings.HasPrefix(d.Name(), ".") {
				skipped.HiddenDirs = append(skipped.HiddenDirs, rel)
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			// Симлинк может указывать куда угодно — не переносим и говорим об этом.
			skipped.Symlinks = append(skipped.Symlinks, rel)
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			skipped.Unreadable = append(skipped.Unreadable, rel)
			return nil
		}
		files = append(files, bundleEntry{
			Name: rel,
			Path: path,
			Size: info.Size(),
		})
		total += info.Size()
		return nil
	})
	if err != nil {
		return "", nil, 0, nil, fmt.Errorf("cannot walk bundle %q: %v", clean, err)
	}
	if len(files) == 0 {
		return "", nil, 0, skipped, errors.New(i18n.T("sdworker.model_share.bundle_empty", clean))
	}
	return clean, files, total, skipped, nil
}

// handleExportBundle — GET/HEAD /api/image/models/export (tar-поток каталога bundle).
//
// HEAD поддержан специально для балансера: перед копированием он спрашивает
// размер и число файлов, не выкачивая 14 ГБ (probeShareSource в internal/api).
func (a *App) handleExportBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "use GET or HEAD")
		return
	}
	name, files, total, skipped, err := a.resolveExportableBundle(r.URL.Query().Get("name"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "bundle_not_found", err.Error())
		return
	}
	if skipped != nil && (len(skipped.HiddenDirs) > 0 || len(skipped.Symlinks) > 0 || len(skipped.Unreadable) > 0) {
		logger.Get().Infow("bundle export: часть записей каталога не переносится",
			"bundle", name,
			"hidden_dirs", strings.Join(skipped.HiddenDirs, ","),
			"symlinks", strings.Join(skipped.Symlinks, ","),
			"unreadable", strings.Join(skipped.Unreadable, ","),
			"files_to_send", len(files),
			"reason", "служебные каталоги загрузчика и симлинки не входят в bundle-контент")
	}

	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("X-Bundle-Name", name)
	w.Header().Set("X-Bundle-Bytes", strconv.FormatInt(total, 10))
	w.Header().Set("X-Bundle-FileCount", strconv.Itoa(len(files)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	tw := tar.NewWriter(w)
	for _, f := range files {
		src, err := os.Open(f.Path)
		if err != nil {
			// Заголовки уже отправлены — прерываем поток: приёмник увидит
			// неполный tar и отклонит импорт (проверка по bytes/files).
			logger.Get().Errorw("bundle export: cannot open file",
				"bundle", name, "file", f.Name, "error", err)
			return
		}
		hdr := bundleTarHeaderR776(f.Name, f.Size)
		if err := tw.WriteHeader(hdr); err != nil {
			_ = src.Close()
			logger.Get().Errorw("bundle export: write header failed",
				"bundle", name, "file", f.Name, "size", f.Size, "error", err)
			return
		}
		if _, err := io.Copy(tw, src); err != nil {
			_ = src.Close()
			logger.Get().Errorw("bundle export: copy failed",
				"bundle", name, "file", f.Name, "error", err)
			return
		}
		_ = src.Close()
	}
	if err := tw.Close(); err != nil {
		logger.Get().Errorw("bundle export: close tar failed", "bundle", name, "error", err)
	}
	logger.Get().Infow("bundle export: tar stream complete",
		"bundle", name, "files", len(files), "bytes", total)
}

// bundleTarHeaderR776 — заголовок записи tar для файла bundle.
//
// R776 (2026-11-26): ФОРМАТ PAX, А НЕ USTAR.
//
// ЖИВОЙ ДЕФЕКТ (приложенный архив, `imageworker`, 2026-11-26 06:40:06):
//
//	ERROR bundle export: write header failed
//	  bundle=qwen-image-2.1 file=qwen3vl_8b_int8_convrot.safetensors
//	  error="archive/tar: cannot encode header: Format specifies USTAR;
//	         and USTAR cannot encode Size=9350798360"
//
// У USTAR размерное поле — 12 байт восьмеричного числа, то есть максимум
// 8 589 934 592 байт (8 ГиБ). Текстовый энкодер Qwen-Image (`qwen3vl_8b`, 9.35 ГБ)
// этот предел превышает, поэтому экспорт обрывался на mid-stream: клиент-приёмник
// получал НЕПОЛНЫЙ tar и отказывал импорту, а оператор видел «не удалось
// поделиться группой модели» без причины. Ровно это и есть «неполная передача
// группы» из жалобы: R759 научил приёмник сверять число файлов и размеры, но
// источник физически не мог отдать файл >8 ГиБ.
//
// PAX — расширение POSIX для больших файлов и длинных имён; его читает любой
// современный tar (GNU tar, bsdtar, Go archive/tar, `tar` в busybox image-образов
// воркеров). Поток остаётся потоковым: PAX добавляет один заголовок расширения
// к записи, а не перестраивает архив.
func bundleTarHeaderR776(rel string, size int64) *tar.Header {
	return &tar.Header{
		Name:     rel,
		Mode:     0o644,
		Size:     size,
		Typeflag: tar.TypeReg,
		Format:   tar.FormatPAX,
	}
}

// handleImportBundle — POST /api/image/models/import (распаковка tar в каталог bundle).
func (a *App) handleImportBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	modelsDir := strings.TrimSpace(a.svc.Config.ModelsDir)
	if modelsDir == "" {
		writeError(w, http.StatusServiceUnavailable, "models directory is not configured")
		return
	}
	q := r.URL.Query()
	rawName := strings.TrimSpace(q.Get("name"))
	name := filepath.Base(rawName)
	if name == "" || name == "." || name == string(filepath.Separator) {
		writeJSONError(w, http.StatusBadRequest, "bundle_name_required", "name is required")
		return
	}
	// Имя bundle — всегда один сегмент каталога. Путь отклоняем явно: молча
	// превратить «sub/bundle» в «bundle» значило бы положить модель не под тем
	// именем, которого ждёт источник.
	if rawName != name || strings.ContainsAny(rawName, `/\`) {
		writeJSONError(w, http.StatusBadRequest, "invalid_bundle_name",
			"name must be a plain directory name (no path separators)")
		return
	}
	finalDir := filepath.Join(modelsDir, name)
	if !pathInsideDir(modelsDir, finalDir) {
		writeJSONError(w, http.StatusBadRequest, "invalid_bundle_name",
			"bundle name escapes the models directory")
		return
	}
	overwrite := q.Get("overwrite") == "1" || strings.EqualFold(q.Get("overwrite"), "true")
	if _, err := os.Stat(finalDir); err == nil && !overwrite {
		writeJSONError(w, http.StatusConflict, "bundle_exists",
			fmt.Sprintf("bundle %q already exists on this worker", name))
		return
	}
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot create models dir: "+err.Error())
		return
	}

	tmpDir := filepath.Join(modelsDir, ".importing-"+name)
	if err := os.RemoveAll(tmpDir); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot clean temp dir: "+err.Error())
		return
	}
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot create temp dir: "+err.Error())
		return
	}

	written, fileCount, err := extractBundleTar(r.Body, tmpDir)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		writeJSONError(w, http.StatusBadRequest, "import_failed",
			i18n.T("sdworker.model_share.extract_failed", err, written, fileCount))
		return
	}

	if want := strings.TrimSpace(q.Get("bytes")); want != "" {
		if expected, perr := strconv.ParseInt(want, 10, 64); perr == nil && expected != written {
			_ = os.RemoveAll(tmpDir)
			writeJSONError(w, http.StatusBadRequest, "size_mismatch",
				i18n.T("sdworker.model_share.bytes_mismatch", written, expected))
			return
		}
	}
	if want := strings.TrimSpace(q.Get("files")); want != "" {
		if expected, perr := strconv.Atoi(want); perr == nil && expected != fileCount {
			_ = os.RemoveAll(tmpDir)
			writeJSONError(w, http.StatusBadRequest, "filecount_mismatch",
				i18n.T("sdworker.model_share.filecount_mismatch", fileCount, expected))
			return
		}
	}

	if overwrite {
		if err := os.RemoveAll(finalDir); err != nil {
			_ = os.RemoveAll(tmpDir)
			writeError(w, http.StatusInternalServerError, "cannot replace existing bundle: "+err.Error())
			return
		}
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		_ = os.RemoveAll(tmpDir)
		writeError(w, http.StatusInternalServerError, "cannot move bundle into place: "+err.Error())
		return
	}

	// Без релоада импортированный bundle не появится в /api/image/models до
	// рестарта воркера: реестр читает каталоги профилей один раз при старте.
	if err := a.svc.ReloadRegistry(); err != nil {
		logger.Get().Warnw("bundle import: registry reload failed (files are on disk)",
			"bundle", name, "error", err)
	}
	logger.Get().Infow("image bundle imported from another backend",
		"bundle", name, "bytes", written, "files", fileCount)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"name":        name,
		"path":        finalDir,
		"bytes":       written,
		"fileCount":   fileCount,
		"registered":  true,
		"modelsCount": len(a.svc.Registry.Names()),
	})
}

// extractBundleTar — распаковать tar в dir, вернув сумму байтов файлов и их число.
//
// R759 (2026-11-25): ВЛОЖЕННЫЕ КАТАЛОГИ РАЗРЕШЕНЫ (относительные пути).
//
// Раньше любой путь с разделителем отклонялся, и bundle с вложенными файлами
// нельзя было ни выгрузить (экспорт их не включал), ни принять. Теперь источник
// отдаёт относительные пути, а приёмник их воспроизводит — с проверкой, что
// итоговый путь остаётся ВНУТРИ каталога распаковки (path traversal) и что это
// обычный файл (симлинки/устройства отклоняются).
func extractBundleTar(r io.Reader, dir string) (int64, int, error) {
	if dir == "" {
		return 0, 0, fmt.Errorf("empty destination")
	}
	tr := tar.NewReader(r)
	var written int64
	var files int
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return written, files, err
		}
		name := hdr.Name
		if name == "" {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			continue // каталоги создаются по мере записи файлов
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return written, files, fmt.Errorf("unsupported tar entry %q (type %c)", name, hdr.Typeflag)
		}
		clean := cleanBundleEntryName(name)
		if clean == "" {
			return written, files, fmt.Errorf("unsafe tar entry %q", name)
		}
		dst := filepath.Join(dir, filepath.FromSlash(clean))
		if !pathInsideDir(dir, dst) || dst == dir {
			return written, files, fmt.Errorf("unsafe tar entry %q", name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return written, files, err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return written, files, err
		}
		n, err := io.Copy(out, tr)
		closeErr := out.Close()
		written += n
		if err != nil {
			return written, files, err
		}
		if closeErr != nil {
			return written, files, closeErr
		}
		files++
	}
	if files == 0 {
		return written, files, errors.New(i18n.T("sdworker.model_share.empty_tar"))
	}
	return written, files, nil
}

// cleanBundleEntryName — безопасное относительное имя записи tar.
//
// Возвращает "" для любой записи, которую нельзя принимать: абсолютный путь,
// «..»-сегмент, буква диска (`C:`), пустое имя, имя из одного «.» или обратные
// слэши (Windows-разделитель в чужом tar — тоже попытка выйти из каталога).
// Разрешённые разделители нормализуются в «/».
func cleanBundleEntryName(name string) string {
	n := strings.TrimSpace(strings.ReplaceAll(name, `\`, `/`))
	n = strings.TrimPrefix(n, "./")
	if n == "" || n == "." {
		return ""
	}
	if strings.HasPrefix(n, "/") || strings.Contains(n, ":") {
		return "" // абсолютный путь или «C:/…»
	}
	parts := strings.Split(n, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		switch p {
		case "", ".", "..":
			return ""
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "/")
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
