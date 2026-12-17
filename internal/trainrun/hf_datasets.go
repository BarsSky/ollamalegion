// hf_datasets.go — R821 (2026-11-30): открытые датасеты доступны из той же
// страницы, где идёт обучение.
//
// ЗАЧЕМ. Оператор спрашивал «есть ли поиск по репозиториям с открытыми данными,
// которые доступны для обучения». Раньше путь был такой: найти датасет в браузере,
// скачать, положить в контейнер через docker cp. Теперь: поиск и загрузка — двумя
// запросами к тренеру, файл сразу оказывается в каталоге датасетов.
//
// ГРАНИЦЫ, КОТОРЫЕ НЕ ПЕРЕХОДИМ.
//   - Загружаем ОДИН файл формата .jsonl/.json (тот, что понимает sft_qlora.py).
//     Parquet честно отклоняем с объяснением: конвертер — это отдельная
//     зависимость (pyarrow/datasets), и притворяться, что «всё готово», нельзя.
//   - Ограничение размера задано явно (maxPullBytes) и сообщается в ошибке.
//   - Имя файла строится из имени репозитория и базового имени файла, потом путь
//     проверяется на выход из каталога датасетов: репозиторий — это ЧУЖИЕ данные,
//     а не команда файловой системе.
package trainrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
)

// HFHost по умолчанию. Переопределяется TRAINER_HF_URL (зеркало в закрытой сети
// — живая потребность, а не гибкость ради гибкости).
const hfDefaultHost = "https://huggingface.co"

// maxPullBytes — предел на загружаемый файл (2 ГиБ). Датасет больше — это уже
// решение оператора, а не «случайная кнопка»: такой файл кладут на том руками.
const maxPullBytes int64 = 2 << 30

// hfSearchTimeout — предел на поиск/листинг (сеть HF отвечает быстро).
const hfSearchTimeout = 15 * time.Second

// HFDataset — результат поиска в Hugging Face Hub.
type HFDataset struct {
	Repo      string   `json:"repo"`
	Downloads int      `json:"downloads"`
	Likes     int      `json:"likes"`
	Updated   string   `json:"updated,omitempty"`
	Tasks     []string `json:"tasks,omitempty"`
	// Note — предупреждение, важное ДО загрузки (например «только parquet»).
	Note string `json:"note,omitempty"`
	URL  string `json:"url,omitempty"`
}

// HFFile — файл внутри репозитория датасета.
type HFFile struct {
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes,omitempty"`
	Loadable bool   `json:"loadable"`
	Note     string `json:"note,omitempty"`
}

// HFConfig — адрес хаба и токен (токен нужен для приватных/лимитированных
// репозиториев). Экспортирован, потому что им пользуется точка входа тренера:
// конфигурация сети — не внутренняя деталь разбора датасета.
type HFConfig struct {
	Base  string
	Token string
}

// HFConfigFromEnv — конфигурация из окружения (TRAINER_HF_URL / TRAINER_HF_TOKEN,
// затем HF_TOKEN).
func HFConfigFromEnv(get func(string) string) HFConfig {
	base := strings.TrimRight(strings.TrimSpace(get("TRAINER_HF_URL")), "/")
	if base == "" {
		base = hfDefaultHost
	}
	token := strings.TrimSpace(get("TRAINER_HF_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(get("HF_TOKEN"))
	}
	return HFConfig{Base: base, Token: token}
}

// SearchHFDatasets — поиск открытых датасетов.
func SearchHFDatasets(ctx context.Context, cfg HFConfig, query string, limit int, client *http.Client) ([]HFDataset, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New(i18n.T("trainrun.hf_datasets.empty_query"))
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if client == nil {
		client = &http.Client{Timeout: hfSearchTimeout}
	}
	u := fmt.Sprintf("%s/api/datasets?search=%s&limit=%d&sort=downloads&direction=-1&full=false",
		cfg.Base, url.QueryEscape(query), limit)
	body, err := hfGet(ctx, cfg, client, u)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID         string   `json:"id"`
		Downloads  int      `json:"downloads"`
		Likes      int      `json:"likes"`
		LastModify string   `json:"lastModified"`
		Tags       []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, errors.New(i18n.T("trainrun.hf_datasets.search_response_parse_failed", err))
	}
	out := make([]HFDataset, 0, len(raw))
	for _, r := range raw {
		if r.ID == "" {
			continue
		}
		out = append(out, HFDataset{
			Repo:      r.ID,
			Downloads: r.Downloads,
			Likes:     r.Likes,
			Updated:   shortDate(r.LastModify),
			Tasks:     hfTasks(r.Tags),
			Note:      "файлы и формат уточняются после выбора",
			URL:       cfg.Base + "/datasets/" + r.ID,
		})
	}
	return out, nil
}

// ListHFFiles — какие файлы есть в репозитории и какие из них загружаемы.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ШАГ. Репозиторий датасета — это не один файл: там README,
// несколько конфигураций, иногда только parquet. Оператор должен видеть, ЧТО
// именно скачает, а не «нажми и посмотрим».
func ListHFFiles(ctx context.Context, cfg HFConfig, repo string, client *http.Client) ([]HFFile, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, errors.New(i18n.T("trainrun.hf_datasets.repo_required"))
	}
	if !validRepoName(repo) {
		return nil, errors.New(i18n.T("trainrun.hf_datasets.repo_name_invalid", repo))
	}
	if client == nil {
		client = &http.Client{Timeout: hfSearchTimeout}
	}
	body, err := hfGet(ctx, cfg, client, cfg.Base+"/api/datasets/"+repo+"?full=false")
	if err != nil {
		return nil, err
	}
	var meta struct {
		Siblings []struct {
			Path string `json:"rfilename"`
		} `json:"siblings"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return nil, errors.New(i18n.T("trainrun.hf_datasets.repo_meta_parse_failed", err))
	}
	out := make([]HFFile, 0, len(meta.Siblings))
	for _, s := range meta.Siblings {
		if s.Path == "" {
			continue
		}
		ext := strings.ToLower(filepath.Ext(s.Path))
		file := HFFile{Path: s.Path}
		switch ext {
		case ".jsonl", ".json":
			file.Loadable = true
		case ".parquet":
			// R844: parquet НЕ «не читается тренером» больше. В образе trainer:torch
			// есть pyarrow, и файл конвертируется в jsonl на загрузке тем же
			// шагом (docs/operations/trainer.ru.md §«Датасеты»). Метка остаётся
			// видимой: оператор должен знать, что после скачивания появится
			// .jsonl, а parquet будет удалён.
			file.Loadable = true
			file.Note = "Parquet: конвертируется в jsonl при загрузке (pyarrow в образе тренера)"
		case ".csv", ".arrow", ".gz", ".zip", ".txt", ".md":
			file.Note = "не датасет обучения (" + ext + ")"
		default:
			file.Note = "формат не поддерживается"
		}
		out = append(out, file)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Loadable != out[j].Loadable {
			return out[i].Loadable
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// PullHFDatasetFile — скачать файл в каталог датасетов.
//
// Возвращает имя датасета (без расширения) — то, что оператор увидит в списке.
func PullHFDatasetFile(ctx context.Context, cfg HFConfig, repo, file, destDir string, client *http.Client) (string, int64, error) {
	repo = strings.TrimSpace(repo)
	file = strings.TrimSpace(file)
	if !validRepoName(repo) {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.repo_name_invalid", repo))
	}
	if file == "" {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.file_required"))
	}
	// Файл тоже чужой: только относительный путь внутри репозитория.
	if filepath.IsAbs(file) || strings.Contains(file, "..") {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.file_path_invalid", file))
	}
	ext := strings.ToLower(filepath.Ext(file))
	if ext != ".jsonl" && ext != ".json" && ext != ".parquet" {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.file_ext_unsupported", file))
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", 0, err
	}
	if client == nil {
		client = &http.Client{Timeout: 0} // загрузка длинная: таймаут задаёт ctx
	}
	u := fmt.Sprintf("%s/datasets/%s/resolve/main/%s", cfg.Base, repo, file)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", 0, err
	}
	if cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, friendlyHFError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.auth_token_required"))
	}
	if resp.StatusCode != http.StatusOK {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.hub_status_on_url", resp.StatusCode, u))
	}

	name := safeDatasetName(repo, file)
	// Датасетом в каталоге считается ТОЛЬКО .jsonl (тренер читает jsonl/json).
	// Parquet сначала ложится рядом как .parquet, конвертируется и удаляется —
	// иначе каталог показывал бы «формат не распознан» на скачанном файле.
	jsonlDest := filepath.Join(destDir, name+".jsonl")
	dest := jsonlDest
	if ext == ".parquet" {
		dest = filepath.Join(destDir, name+".parquet")
	}
	if rel, relErr := filepath.Rel(filepath.Clean(destDir), dest); relErr != nil ||
		rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.file_name_outside", name))
	}

	tmp, err := os.CreateTemp(destDir, ".hf-*.part")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	written, copyErr := io.Copy(tmp, io.LimitReader(resp.Body, maxPullBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpName)
		if copyErr != nil {
			return "", 0, friendlyHFError(copyErr)
		}
		return "", 0, closeErr
	}
	if written > maxPullBytes {
		_ = os.Remove(tmpName)
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.file_too_large", humanBytes(maxPullBytes)))
	}
	if written == 0 {
		_ = os.Remove(tmpName)
		return "", 0, errors.New(i18n.T("trainrun.hf_datasets.empty_file"))
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return "", 0, err
	}
	if ext == ".parquet" {
		// R844: конвертация ПОСЛЕ скачивания и ДО возврата: недоконвертированный
		// файл не должен появиться в каталоге датасетов вовсе.
		if err := convertParquetToJSONL(ctx, dest, jsonlDest); err != nil {
			_ = os.Remove(dest)
			return "", 0, err
		}
		_ = os.Remove(dest)
		info, statErr := os.Stat(jsonlDest)
		if statErr != nil {
			return "", 0, errors.New(i18n.T("trainrun.hf_datasets.converter_no_jsonl", statErr))
		}
		return name, info.Size(), nil
	}
	return name, written, nil
}

// --- вспомогательное -------------------------------------------------------

// hfGet — GET к хабу с токеном и разбором типовых ошибок.
func hfGet(ctx context.Context, cfg HFConfig, client *http.Client, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, friendlyHFError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(i18n.T("trainrun.hf_datasets.hub_status", resp.StatusCode, u))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// friendlyHFError — сеть недоступна/таймаут: объяснить, а не показать «dial tcp».
func friendlyHFError(err error) error {
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "timeout"):
		return errors.New(i18n.T("trainrun.hf_datasets.hub_timeout", err))
	case strings.Contains(msg, "no such host"):
		return errors.New(i18n.T("trainrun.hf_datasets.hub_dns_failed"))
	default:
		return err
	}
}

// validRepoName — «owner/name», без пробелов и переходов вверх.
func validRepoName(repo string) bool {
	if strings.Count(repo, "/") != 1 {
		return false
	}
	for _, part := range strings.Split(repo, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, " \t\r\n\\") {
			return false
		}
	}
	return true
}

// safeDatasetName — читаемое и безопасное имя файла из репозитория и файла.
//
// «owner/dataset-name.jsonl» → «owner__dataset-name». Имя репозитория сохраняется,
// потому что датасетов с именем data.jsonl в хабе тысячи, и без владельца
// непонятно, откуда файл.
func safeDatasetName(repo, file string) string {
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	if base == "" {
		base = "dataset"
	}
	raw := repo + "__" + base
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		default:
			// Точки, слэши и всё остальное — в дефис. Точки намеренно НЕ
			// сохраняются: имя приходит из чужого репозитория, а «..» в имени
			// файла — это разговор с файловой системой, которого мы не ведём.
			b.WriteRune('-')
		}
	}
	name := strings.Trim(b.String(), "-.")
	if name == "" {
		name = "dataset"
	}
	return name
}

// shortDate — «2026-11-30T12:34:56.000Z» → «2026-11-30».
func shortDate(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// hfTasks — человекочитаемые задачи из тегов хаба (остальные теги не нужны).
func hfTasks(tags []string) []string {
	out := make([]string, 0, 4)
	for _, t := range tags {
		low := strings.ToLower(t)
		switch {
		case strings.HasPrefix(low, "task_categories:"):
			out = append(out, strings.TrimPrefix(low, "task_categories:"))
		case strings.HasPrefix(low, "language:"):
			out = append(out, strings.TrimPrefix(low, "language:"))
		}
		if len(out) >= 4 {
			break
		}
	}
	return out
}

// humanBytes — размер словами (2 ГиБ, 350 МБ).
func humanBytes(n int64) string {
	const (
		mib = 1 << 20
		gib = 1 << 30
	)
	if n >= gib {
		return strconv.FormatFloat(float64(n)/gib, 'f', 0, 64) + " ГиБ"
	}
	return strconv.FormatFloat(float64(n)/mib, 'f', 0, 64) + " МБ"
}
