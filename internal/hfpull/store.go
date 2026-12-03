package hfpull

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Store — каталог установки весов: раскладка, манифест, докачиваемая загрузка.
//
// РАСКЛАДКА. <root>/<owner>/<name>/<revision>/<путь в репозитории>. Не
// HF-кеш с symlink'ами в blobs/: кеш хорош для transformers, но симлинки
// требуют прав на Windows и ломаются при копировании тома между машинами, а
// движки (ACE-Step, Hunyuan3D) прекрасно грузятся из обычного каталога. Зато
// раскладка читаема глазами: «какие веса стоят» = `ls`.
type Store struct {
	// Root — корень установки (том воркера).
	Root string
	// Client — откуда качать (nil — клиент по умолчанию с HF_TOKEN/HF_ENDPOINT).
	Client *Client
	// MaxFileBytes — потолок одного файла. 0 — без потолка.
	MaxFileBytes int64
	// MaxTotalBytes — потолок источника целиком. 0 — без потолка.
	MaxTotalBytes int64
	// Concurrency — сколько файлов качать одновременно.
	Concurrency int
	// Retries — сколько раз повторять сетевую ошибку (0 — один проход).
	Retries int
	// ProgressEvery — частота отдачи прогресса.
	ProgressEvery time.Duration
	// Logf — журнал (nil — молча).
	Logf func(format string, args ...any)
}

// manifestName — манифест установки внутри каталога ревизии.
//
// ЗАЧЕМ МАНИФЕСТ. «Готово/не готово» нельзя определять по «каталог непустой»:
// прерванная загрузка оставляет .part и часть настоящих файлов, и воркер
// счёл бы модель установленной. Манифест пишется последним и атомарно, поэтому
// его наличие и совпадение размеров — единственный честный признак установки.
const manifestName = "hf-manifest.json"

// manifestVersion — версия формата: раскладка может измениться, и старый
// манифест должен читаться как «другая версия», а не как «файлов нет».
const manifestVersion = 1

// ManifestFile — файл установки.
type ManifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
}

// Manifest — что именно лежит в каталоге установки.
type Manifest struct {
	Version     int            `json:"version"`
	Repo        string         `json:"repo"`
	Revision    string         `json:"revision"`
	Endpoint    string         `json:"endpoint,omitempty"`
	TotalBytes  int64          `json:"totalBytes"`
	InstalledAt time.Time      `json:"installedAt"`
	Files       []ManifestFile `json:"files"`
}

// PartialFile — недокачанный файл (.part). Показывается оператору: «скачано
// 6.2 из 10 ГБ» отвечает на вопрос «почему не готово», а пустой список — нет.
type PartialFile struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// Install — состояние установки источника. Годится и для гейта («можно ли
// запускать»), и для экрана источников («что скачано»).
type Install struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	Dir      string `json:"dir"`
	Ready    bool   `json:"ready"`
	// Reason — почему не готово (человеческий текст). Пусто при Ready.
	Reason string `json:"reason,omitempty"`
	// Expected — шаблоны источника: что вообще требуется.
	Expected []string `json:"expected,omitempty"`
	// Files — файлы из манифеста (после успешной установки совпадают с диском).
	Files []ManifestFile `json:"files,omitempty"`
	// Missing — файлы манифеста, которых нет или размер не тот.
	Missing []string `json:"missing,omitempty"`
	// Uncovered — шаблоны источника, которым не соответствует НИ ОДИН файл
	// манифеста: установка сделана, но не тем набором (например, вручную
	// скачали только config.json). Без этой проверки подмножество выглядело бы
	// как «модель готова».
	Uncovered []string `json:"uncovered,omitempty"`
	// Partials — недокачанные файлы.
	Partials []PartialFile `json:"partials,omitempty"`
	// TotalBytes/InstalledBytes — объёмы: для прогресса и для UI.
	TotalBytes     int64     `json:"totalBytes"`
	InstalledBytes int64     `json:"installedBytes"`
	InstalledAt    time.Time `json:"installedAt,omitempty"`
}

// Progress — снимок загрузки для клиента UI.
type Progress struct {
	Repo           string `json:"repo"`
	Revision       string `json:"revision"`
	Label          string `json:"label,omitempty"`
	Phase          string `json:"phase"`
	FilesTotal     int    `json:"filesTotal"`
	FilesDone      int    `json:"filesDone"`
	File           string `json:"file,omitempty"`
	FileBytesDone  int64  `json:"fileBytesDone"`
	FileBytesTotal int64  `json:"fileBytesTotal"`
	BytesTotal     int64  `json:"bytesTotal"`
	BytesDone      int64  `json:"bytesDone"`
	Percent        int    `json:"percent"`
}

// Фазы прогресса.
const (
	PhaseResolving   = "resolving"
	PhaseDownloading = "downloading"
	PhaseDone        = "done"
)

// ProgressFunc — приёмник прогресса. Вызывается из нескольких горутин (файлы
// качаются параллельно), поэтому принимающая сторона обязана быть
// потокобезопасной.
type ProgressFunc func(Progress)

// client возвращает клиента (nil-safe: Store без явного клиента работает на
// окружении).
func (s *Store) client() *Client {
	if s.Client != nil {
		return s.Client
	}
	s.Client = NewClientFromEnv(nil)
	return s.Client
}

func (s *Store) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Store) concurrency() int {
	if s.Concurrency > 0 {
		return s.Concurrency
	}
	return 2
}

func (s *Store) progressEvery() time.Duration {
	if s.ProgressEvery > 0 {
		return s.ProgressEvery
	}
	return 250 * time.Millisecond
}

// Dir — каталог установки источника. Ошибка только на невалидном источнике.
func (s *Store) Dir(src Source) (string, error) {
	norm, err := src.Normalized()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s.Root) == "" {
		return "", &Error{Kind: KindUsage, Op: "установка", Repo: norm.Repo,
			Message: "не задан корень загрузок", Hint: "MEDIA_HF_ROOT"}
	}
	owner, name, _ := strings.Cut(norm.Repo, "/")
	return filepath.Join(s.Root, owner, name, norm.Revision), nil
}

// State читает состояние установки С ДИСКА, без сети. Именно эта функция
// решает, можно ли запускать модель: сеть у воркера может быть закрыта, а
// решение всё равно нужно.
func (s *Store) State(src Source) (Install, error) {
	norm, err := src.Normalized()
	if err != nil {
		return Install{}, err
	}
	dir, err := s.Dir(norm)
	if err != nil {
		return Install{}, err
	}
	out := Install{
		Repo:     norm.Repo,
		Revision: norm.Revision,
		Dir:      dir,
		Expected: norm.Files,
	}

	raw, readErr := os.ReadFile(filepath.Join(dir, manifestName))
	switch {
	case readErr != nil && os.IsNotExist(readErr):
		out.Partials = scanPartials(dir)
		if len(out.Partials) > 0 {
			out.Reason = "загрузка не завершена (манифеста нет)"
		} else {
			out.Reason = "модель не установлена"
		}
		return out, nil
	case readErr != nil:
		out.Reason = fmt.Sprintf("манифест не читается: %v", readErr)
		return out, nil
	}

	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		out.Reason = "манифест повреждён: " + err.Error()
		return out, nil
	}
	if m.Version != manifestVersion {
		out.Reason = fmt.Sprintf("манифест версии %d, ожидалась %d", m.Version, manifestVersion)
		return out, nil
	}
	if m.Repo != "" && m.Repo != norm.Repo {
		out.Reason = fmt.Sprintf("манифест от другого репозитория (%s)", m.Repo)
		return out, nil
	}
	out.Files = m.Files
	out.InstalledAt = m.InstalledAt
	out.TotalBytes = m.TotalBytes
	if out.TotalBytes == 0 {
		for _, f := range m.Files {
			out.TotalBytes += f.Size
		}
	}

	for _, f := range m.Files {
		dest, err := safeJoin(dir, f.Path)
		if err != nil {
			out.Missing = append(out.Missing, f.Path)
			continue
		}
		st, err := os.Stat(dest)
		if err != nil || st.IsDir() {
			out.Missing = append(out.Missing, f.Path)
			continue
		}
		out.InstalledBytes += st.Size()
		if f.Size > 0 && st.Size() != f.Size {
			out.Missing = append(out.Missing, f.Path)
		}
	}
	out.Partials = scanPartials(dir)
	// Покрытие источника: каждый шаблон обязан найтись среди файлов манифеста.
	// Иначе «поставили только config.json» выглядело бы готовой моделью, хотя
	// весов нет — гейт пустил бы задание, которое упадёт в движке.
	for _, pattern := range norm.Files {
		covered := false
		for _, f := range m.Files {
			if MatchPath(pattern, f.Path) {
				covered = true
				break
			}
		}
		if !covered {
			out.Uncovered = append(out.Uncovered, pattern)
		}
	}
	switch {
	case len(m.Files) == 0:
		out.Reason = "манифест пуст: нечего проверять"
	case len(out.Missing) > 0:
		out.Reason = fmt.Sprintf("не хватает файлов: %d из %d", len(out.Missing), len(m.Files))
	case len(out.Uncovered) > 0:
		out.Reason = fmt.Sprintf("установка не покрывает источник: нет файлов по шаблону %q", out.Uncovered[0])
	default:
		out.Ready = true
	}
	return out, nil
}

// scanPartials собирает .part-файлы в каталоге установки (для объяснения
// «почему не готово»). Ошибки чтения игнорируются: это диагностика.
func scanPartials(dir string) []PartialFile {
	var out []PartialFile
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".part") {
			return nil
		}
		if st, statErr := d.Info(); statErr == nil {
			rel, relErr := filepath.Rel(dir, p)
			if relErr != nil {
				rel = p
			}
			out = append(out, PartialFile{Path: filepath.ToSlash(strings.TrimSuffix(rel, ".part")), Bytes: st.Size()})
		}
		return nil
	})
	return out
}

// Pull скачивает источник и пишет манифест. Возвращает состояние (его же
// отдаёт State — одна форма ответа на «что с моделью»).
//
// Частичный успех НЕ оставляет манифеста: половина файлов — это не установка,
// а .part-файлы, которые видны в Partials и будут докачаны следующим Pull.
func (s *Store) Pull(ctx context.Context, src Source, prog ProgressFunc) (Install, error) {
	norm, err := src.Normalized()
	if err != nil {
		return Install{}, err
	}
	dir, err := s.Dir(norm)
	if err != nil {
		return Install{}, err
	}
	emit := prog
	if emit == nil {
		emit = func(Progress) {}
	}
	emit(Progress{Repo: norm.Repo, Revision: norm.Revision, Label: norm.Label, Phase: PhaseResolving})

	files, err := s.client().Resolve(ctx, norm)
	if err != nil {
		return Install{}, err
	}

	var total int64
	for _, f := range files {
		if f.Size < 0 {
			f.Size = 0
		}
		if s.MaxFileBytes > 0 && f.Size > s.MaxFileBytes {
			return Install{}, &Error{Kind: KindLimit, Op: "установка", Repo: norm.Repo, Path: f.Path,
				Message: fmt.Sprintf("файл %s весит %d МиБ, лимит %d МиБ",
					f.Path, f.Size>>20, s.MaxFileBytes>>20),
				Hint: HintFor(KindLimit)}
		}
		total += f.Size
	}
	if s.MaxTotalBytes > 0 && total > s.MaxTotalBytes {
		return Install{}, &Error{Kind: KindLimit, Op: "установка", Repo: norm.Repo,
			Message: fmt.Sprintf("источник весит %d МиБ, лимит %d МиБ", total>>20, s.MaxTotalBytes>>20),
			Hint:    HintFor(KindLimit)}
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Install{}, &Error{Kind: KindUsage, Op: "установка", Repo: norm.Repo, Err: err,
			Message: "не создать каталог установки"}
	}

	state := newProgressState(norm, files, total, emit, s.progressEvery())
	state.setPhase(PhaseDownloading)

	pullCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
	)
	sem := make(chan struct{}, s.concurrency())
	for _, f := range files {
		f := f
		dest, joinErr := safeJoin(dir, f.Path)
		if joinErr != nil {
			return Install{}, joinErr
		}
		if bytes, ok := alreadyInstalled(dest, f); ok {
			state.markDone(f.Path, bytes)
			s.logf("hfpull: %s уже на диске (%d байт)", f.Path, bytes)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return Install{}, &Error{Kind: KindUsage, Op: "установка", Repo: norm.Repo, Path: f.Path, Err: err,
				Message: "не создать каталог файла"}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-pullCtx.Done():
				return
			}
			defer func() { <-sem }()
			if err := s.fetchFile(pullCtx, norm, f, dest, state); err != nil {
				errOnce.Do(func() { firstErr = err })
				cancel()
				return
			}
			// Файл закрыт: иначе счётчик «готово файлов» остался бы нулевым, а
			// процент (по байтам) дошёл до 100 — два числа об одном и том же
			// противоречили бы друг другу в одном ответе.
			if st, statErr := os.Stat(dest); statErr == nil {
				state.markDone(f.Path, st.Size())
			} else {
				state.markDone(f.Path, f.Size)
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		st, _ := s.State(norm)
		return st, firstErr
	}
	if err := ctx.Err(); err != nil {
		st, _ := s.State(norm)
		return st, &Error{Kind: KindCanceled, Op: "установка", Repo: norm.Repo, Err: err, Hint: "загрузка отменена"}
	}

	manifest := Manifest{
		Version:     manifestVersion,
		Repo:        norm.Repo,
		Revision:    norm.Revision,
		Endpoint:    s.client().Endpoint(),
		InstalledAt: time.Now().UTC(),
		Files:       make([]ManifestFile, 0, len(files)),
	}
	for _, f := range files {
		manifest.Files = append(manifest.Files, ManifestFile{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
		manifest.TotalBytes += f.Size
	}
	if err := writeManifest(dir, manifest); err != nil {
		return Install{}, wrapWrite("манифест установки", norm.Repo, err)
	}
	st, err := s.State(norm)
	if err != nil {
		return Install{}, err
	}
	state.finish(st)
	return st, nil
}

// alreadyInstalled отвечает, можно ли пропустить файл: он есть и его размер
// совпадает с ожидаемым. sha256 существующего файла заново не считается —
// проверка при загрузке уже была, а пересчёт десяти гигабайт на каждый Pull
// превратил бы «уже установлено» в минуты чтения диска.
func alreadyInstalled(dest string, f FileInfo) (int64, bool) {
	st, err := os.Stat(dest)
	if err != nil || st.IsDir() {
		return 0, false
	}
	if f.Size <= 0 {
		// Размер неизвестен (обычный, не-LFS файл без size) — считаем готовым:
		// перекачивать «на всякий случай» дороже, чем ошибиться в пользу диска.
		return st.Size(), true
	}
	if st.Size() == f.Size {
		return st.Size(), true
	}
	return 0, false
}

// fetchFile качает один файл в <dest>.part и переименовывает его в dest только
// после сверки размера и sha256.
func (s *Store) fetchFile(ctx context.Context, src Source, f FileInfo, dest string, st *progressState) error {
	part := dest + ".part"

	resume := int64(0)
	if info, err := os.Stat(part); err == nil && !info.IsDir() {
		resume = info.Size()
		if f.Size > 0 && resume > f.Size {
			// Частичный файл больше ожидаемого: он не может быть префиксом.
			if err := os.Remove(part); err != nil {
				return wrapWrite("удаление битого .part", f.Path, err)
			}
			resume = 0
		}
	}
	if f.Size > 0 && resume == f.Size {
		// Уже скачано целиком, осталось проверить и переименовать.
		return s.finalize(f, part, dest, src)
	}

	var hasher hash.Hash
	if f.SHA256 != "" {
		hasher = sha256.New()
		if resume > 0 {
			if err := hashFilePrefix(part, resume, hasher); err != nil {
				return wrapWrite("чтение .part для сверки", f.Path, err)
			}
		}
	}

	attempts := s.Retries + 1
	if attempts < 1 {
		attempts = 1
	}
	restarted := false
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return &Error{Kind: KindCanceled, Op: "загрузка", Repo: src.Repo, Path: f.Path, Err: err, Hint: "загрузка отменена"}
		}
		urlStr := s.client().resolveURL(src.Repo, src.Revision, f.Path)
		header := http.Header{}
		if resume > 0 {
			header.Set("Range", "bytes="+strconv.FormatInt(resume, 10)+"-")
		}
		resp, err := s.client().do(ctx, "загрузка", src.Repo, f.Path, urlStr, header)
		if err != nil {
			lastErr = err
			if retryable(err) && attempt < attempts-1 {
				s.logf("hfpull: %s: повтор после ошибки: %v", f.Path, err)
				if !sleepCtx(ctx, backoff(attempt)) {
					return canceled(ctx, src, f.Path)
				}
				continue
			}
			return err
		}

		// Сервер проигнорировал Range (200 вместо 206): начинаем файл заново,
		// иначе в .part оказался бы мусор из двух разных ответов.
		if resp.StatusCode == http.StatusOK && resume > 0 {
			resp.Body.Close()
			if restarted {
				return &Error{Kind: KindServer, Op: "загрузка", Repo: src.Repo, Path: f.Path,
					Message: "хаб не поддерживает докачку (Range), файл скачан заново дважды", Hint: HintFor(KindServer)}
			}
			restarted = true
			if err := os.Remove(part); err != nil {
				return wrapWrite("сброс .part", f.Path, err)
			}
			resume = 0
			if hasher != nil {
				hasher = sha256.New()
			}
			st.setFileBytes(f.Path, 0)
			continue
		}
		if resp.StatusCode == http.StatusPartialContent && resume > 0 {
			if start, ok := contentRangeStart(resp.Header.Get("Content-Range")); ok && start != resume {
				resp.Body.Close()
				return &Error{Kind: KindIntegrity, Op: "загрузка", Repo: src.Repo, Path: f.Path,
					Message: fmt.Sprintf("хаб отдал докачку с позиции %d вместо %d", start, resume),
					Hint:    HintFor(KindIntegrity)}
			}
		}

		expected := resp.ContentLength
		if expected > 0 {
			st.setFileTotal(f.Path, resume+expected)
		} else {
			st.setFileTotal(f.Path, f.Size)
		}

		flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
		out, err := os.OpenFile(part, flags, 0o644)
		if err != nil {
			resp.Body.Close()
			return wrapWrite("открытие .part", f.Path, err)
		}
		writers := []io.Writer{out}
		if hasher != nil {
			writers = append(writers, hasher)
		}
		var sink io.Writer
		if len(writers) == 1 {
			sink = writers[0]
		} else {
			sink = io.MultiWriter(writers...)
		}
		reader := &progressReader{r: resp.Body, st: st, file: f.Path}
		_, copyErr := io.CopyBuffer(sink, reader, make([]byte, 256<<10))
		closeErr := out.Close()
		resp.Body.Close()
		if copyErr != nil {
			lastErr = copyErr
			if ctxErr := ctx.Err(); ctxErr != nil {
				return canceled(ctx, src, f.Path)
			}
			if attempt < attempts-1 {
				// Докачиваем с того, что уже лежит: следующий заход начнётся с
				// фактического размера .part.
				if info, statErr := os.Stat(part); statErr == nil {
					resume = info.Size()
				}
				s.logf("hfpull: %s: обрыв на %d байт, повтор: %v", f.Path, resume, copyErr)
				if !sleepCtx(ctx, backoff(attempt)) {
					return canceled(ctx, src, f.Path)
				}
				continue
			}
			return &Error{Kind: KindNetwork, Op: "загрузка", Repo: src.Repo, Path: f.Path, Err: copyErr,
				Message: "соединение оборвалось", Hint: HintFor(KindNetwork)}
		}
		if closeErr != nil {
			return wrapWrite("запись .part", f.Path, closeErr)
		}

		info, statErr := os.Stat(part)
		if statErr != nil {
			return wrapWrite("проверка .part", f.Path, statErr)
		}
		if f.Size > 0 && info.Size() != f.Size {
			if attempt < attempts-1 {
				resume = info.Size()
				if !sleepCtx(ctx, backoff(attempt)) {
					return canceled(ctx, src, f.Path)
				}
				continue
			}
			return &Error{Kind: KindIntegrity, Op: "загрузка", Repo: src.Repo, Path: f.Path,
				Message: fmt.Sprintf("размер не совпал: скачано %d, ожидалось %d байт", info.Size(), f.Size),
				Hint:    HintFor(KindIntegrity)}
		}
		if hasher != nil {
			got := hex.EncodeToString(hasher.Sum(nil))
			if !strings.EqualFold(got, f.SHA256) {
				// Повреждённый .part ядовит для докачки: его удаляем, чтобы
				// следующий Pull начал файл заново, а не продолжил мусор.
				_ = os.Remove(part)
				st.setFileBytes(f.Path, 0)
				return &Error{Kind: KindIntegrity, Op: "загрузка", Repo: src.Repo, Path: f.Path,
					Message: fmt.Sprintf("sha256 не совпал: получено %s, ожидалось %s", got, f.SHA256),
					Hint:    HintFor(KindIntegrity)}
			}
		}
		return s.renameInto(f, part, dest, src)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("исчерпаны попытки")
	}
	return &Error{Kind: KindNetwork, Op: "загрузка", Repo: src.Repo, Path: f.Path, Err: lastErr,
		Message: "загрузка не удалась", Hint: HintFor(KindNetwork)}
}

// finalize — файл уже целиком в .part: проверить sha256 (если известен) и
// переименовать.
func (s *Store) finalize(f FileInfo, part, dest string, src Source) error {
	if f.SHA256 != "" {
		got, err := hashFile(part)
		if err != nil {
			return wrapWrite("сверка .part", f.Path, err)
		}
		if !strings.EqualFold(got, f.SHA256) {
			_ = os.Remove(part)
			return &Error{Kind: KindIntegrity, Op: "загрузка", Repo: src.Repo, Path: f.Path,
				Message: fmt.Sprintf("sha256 не совпал: получено %s, ожидалось %s", got, f.SHA256),
				Hint:    HintFor(KindIntegrity)}
		}
	}
	return s.renameInto(f, part, dest, src)
}

// renameInto переносит .part на место целевого файла.
//
// Windows не умеет переименовать поверх существующего файла, поэтому старый
// dest удаляется заранее: раз мы дошли сюда, размер совпал, но старое
// содержимое могло быть обрезано (например, ручное удаление куска).
func (s *Store) renameInto(f FileInfo, part, dest string, src Source) error {
	if _, err := os.Stat(dest); err == nil {
		if err := os.Remove(dest); err != nil {
			return wrapWrite("замена файла", f.Path, err)
		}
	}
	if err := os.Rename(part, dest); err != nil {
		// Устройства томов могут различаться (.part рядом с dest, так что
		// обычно нет): тогда копируем и удаляем.
		if copyErr := copyFile(part, dest); copyErr != nil {
			return &Error{Kind: KindUsage, Op: "установка", Repo: src.Repo, Path: f.Path, Err: copyErr,
				Message: "не удалось переименовать .part в целевой файл"}
		}
		_ = os.Remove(part)
	}
	return nil
}

// canceled — ошибка отмены контекста.
func canceled(ctx context.Context, src Source, p string) error {
	err := ctx.Err()
	if err == nil {
		err = context.Canceled
	}
	return &Error{Kind: KindCanceled, Op: "загрузка", Repo: src.Repo, Path: p, Err: err, Hint: "загрузка отменена"}
}

// retryable — повторяем ли ошибку. Ошибки хаба (gated/404/лимит/путь) НЕ
// повторяются: повтор не изменит статус, а только задержит ответ оператору.
func retryable(err error) bool {
	switch KindOf(err) {
	case KindNetwork, KindServer:
		return true
	default:
		return false
	}
}

// backoff — пауза перед повтором.
func backoff(attempt int) time.Duration {
	d := time.Duration(attempt+1) * 500 * time.Millisecond
	if d > 5*time.Second {
		d = 5 * time.Second
	}
	return d
}

// sleepCtx ждёт d или отмены контекста.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// contentRangeStart разбирает начало диапазона из "bytes 100-199/1000".
func contentRangeStart(v string) (int64, bool) {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "bytes ") {
		return 0, false
	}
	rest := strings.TrimPrefix(v, "bytes ")
	end := strings.IndexAny(rest, "-/")
	if end <= 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// writeManifest пишет манифест атомарно: .tmp + rename. Читатель либо видит
// старый манифест, либо новый — обрезанного JSON не бывает.
func writeManifest(dir string, m Manifest) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(dir, manifestName+".tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	final := filepath.Join(dir, manifestName)
	_ = os.Remove(final)
	return os.Rename(tmp, final)
}

// Remove удаляет установку источника с диска и подчищает пустые каталоги
// owner/name. Возвращает удалённый путь.
func (s *Store) Remove(src Source) (string, error) {
	dir, err := s.Dir(src)
	if err != nil {
		return "", err
	}
	if err := os.RemoveAll(dir); err != nil {
		return dir, &Error{Kind: KindUsage, Op: "удаление", Repo: src.Repo, Err: err,
			Message: "не удалить каталог установки"}
	}
	// Пустые каталоги owner/name после удаления ревизии — мусор на томе.
	for parent := filepath.Dir(dir); parent != s.Root && strings.HasPrefix(parent, s.Root); parent = filepath.Dir(parent) {
		if err := os.Remove(parent); err != nil {
			break
		}
	}
	return dir, nil
}

// safeJoin склеивает каталог установки и относительный путь файла, отказывая
// любому пути, который выходит за каталог. Путь приходит из ответа хаба, то
// есть из внешних данных: доверять ему нельзя.
func safeJoin(dir, rel string) (string, error) {
	clean := strings.ReplaceAll(rel, "\\", "/")
	if clean == "" {
		return "", &Error{Kind: KindPath, Op: "установка", Path: rel, Message: "пустой путь файла"}
	}
	if strings.HasPrefix(clean, "/") || (len(clean) > 1 && clean[1] == ':') {
		return "", &Error{Kind: KindPath, Op: "установка", Path: rel, Message: "абсолютный путь файла", Hint: HintFor(KindPath)}
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == ".." || seg == "." {
			return "", &Error{Kind: KindPath, Op: "установка", Path: rel, Message: "путь выходит за каталог установки", Hint: HintFor(KindPath)}
		}
	}
	joined := filepath.Join(dir, filepath.FromSlash(clean))
	relCheck, err := filepath.Rel(dir, joined)
	if err != nil || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		return "", &Error{Kind: KindPath, Op: "установка", Path: rel, Message: "путь выходит за каталог установки", Hint: HintFor(KindPath)}
	}
	return joined, nil
}

// copyFile — резервный путь, когда rename невозможен (разные устройства).
func copyFile(srcPath, dstPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func wrapWrite(what, path string, err error) *Error {
	return &Error{Kind: KindUsage, Op: what, Path: path, Err: err, Message: "запись на диск не удалась"}
}

// hashFilePrefix хеширует первые n байт файла (докачка: уже скачанный префикс
// обязан войти в sha256 итогового файла).
func hashFilePrefix(p string, n int64, h hash.Hash) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.CopyN(h, f, n)
	if err == io.EOF {
		return nil
	}
	return err
}

// hashFile считает sha256 файла целиком.
func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// progressReader считает байты и отдаёт прогресс.
type progressReader struct {
	r    io.Reader
	st   *progressState
	file string
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.st.addBytes(p.file, int64(n))
	}
	return n, err
}

// progressState — общий счётчик прогресса загрузки на несколько файлов.
type progressState struct {
	mu        sync.Mutex
	src       Source
	files     []FileInfo
	total     int64
	done      map[string]int64 // путь -> байт готово (полностью = размер)
	fileTotal map[string]int64
	doneFiles map[string]bool
	emit      ProgressFunc
	every     time.Duration
	last      time.Time
	phase     string
}

func newProgressState(src Source, files []FileInfo, total int64, emit ProgressFunc, every time.Duration) *progressState {
	return &progressState{
		src:       src,
		files:     files,
		total:     total,
		done:      map[string]int64{},
		fileTotal: map[string]int64{},
		doneFiles: map[string]bool{},
		emit:      emit,
		every:     every,
		phase:     PhaseDownloading,
	}
}

func (p *progressState) setPhase(phase string) {
	p.mu.Lock()
	p.phase = phase
	p.mu.Unlock()
	p.report("")
}

func (p *progressState) setFileTotal(file string, n int64) {
	p.mu.Lock()
	p.fileTotal[file] = n
	p.mu.Unlock()
	p.report(file)
}

func (p *progressState) setFileBytes(file string, n int64) {
	p.mu.Lock()
	p.done[file] = n
	p.mu.Unlock()
	p.report(file)
}

func (p *progressState) addBytes(file string, n int64) {
	p.mu.Lock()
	p.done[file] += n
	p.mu.Unlock()
	p.report(file)
}

func (p *progressState) markDone(file string, bytes int64) {
	p.mu.Lock()
	p.done[file] = bytes
	p.doneFiles[file] = true
	p.mu.Unlock()
	p.report(file)
}

// report отдаёт снимок прогресса, соблюдая частоту (каждая запись байт не
// должна превращаться в HTTP-ответ).
func (p *progressState) report(current string) {
	now := time.Now()
	p.mu.Lock()
	if !p.last.IsZero() && now.Sub(p.last) < p.every {
		p.mu.Unlock()
		return
	}
	p.last = now
	snapshot := p.snapshotLocked(current)
	p.mu.Unlock()
	p.emit(snapshot)
}

// finish отдаёт финальный снимок.
func (p *progressState) finish(inst Install) {
	p.mu.Lock()
	p.phase = PhaseDone
	p.mu.Unlock()
	p.last = time.Time{}
	p.report("")
}

func (p *progressState) snapshotLocked(current string) Progress {
	var done int64
	filesDone := 0
	for _, f := range p.files {
		done += p.done[f.Path]
		if p.doneFiles[f.Path] {
			filesDone++
		}
	}
	pct := 0
	if p.total > 0 {
		pct = int(done * 100 / p.total)
		if pct > 100 {
			pct = 100
		}
	} else if len(p.files) > 0 {
		pct = filesDone * 100 / len(p.files)
	}
	return Progress{
		Repo:           p.src.Repo,
		Revision:       p.src.Revision,
		Label:          p.src.Label,
		Phase:          p.phase,
		FilesTotal:     len(p.files),
		FilesDone:      filesDone,
		File:           current,
		FileBytesDone:  p.done[current],
		FileBytesTotal: p.fileTotal[current],
		BytesTotal:     p.total,
		BytesDone:      done,
		Percent:        pct,
	}
}
