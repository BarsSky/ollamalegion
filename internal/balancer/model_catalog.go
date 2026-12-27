package balancer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// R91 (2026-10-09): каталог моделей НА ДИСКЕ по бэкендам.
//
// ЗАЧЕМ. Балансер знал только «что ЗАГРУЖЕНО» (llamaMetrics[].LoadedModels и
// metricsMgr.BackendMetrics), но не «что ЛЕЖИТ НА ДИСКЕ». Из этого следовали две
// проблемы, обе найдены нагрузочным прогоном на двух машинах:
//
//  1. Текстовый запрос мог уйти на узел с пустым каталогом моделей и получить
//     503 model_not_found, хотя на другом узле файл лежит (у CPPWORKER-34 каталог
//     пуст, у cppworker-gpu-bundled-agent — gemma-4). Выбор был «первый healthy из
//     обхода карты»: наличие файла не проверялось вообще.
//  2. Поднять модель на втором узле (когда на первом она не загружена) было
//     нельзя: загрузка на узел без файла — та же 503, а какой узел имеет файл,
//     балансер не знал. Это блокировало безопасный cross-node warmup.
//
// ИСТОЧНИК ДАННЫХ: GET <worker>/api/models/files — тот же ответ, что рисует
// страница GGUF (files[].name + aliases[].name); токен воркера добавляем, если он
// есть у записи бэкенда. Файлы — основа; алиасы тоже кладём в набор, потому что
// клиент может попросить модель по имени алиаса (POST /api/create).
//
// СВЕЖЕСТЬ. Каталог — кэш, а не истина в последней инстанции:
//   - обновляется фоновым циклом (в poller'е метрик llama.cpp) с интервалом
//     LB_MODEL_CATALOG_REFRESH_SEC (default 300, 0 = выключить);
//   - обновляется по требованию, когда выбор бэкенда увидел протухшую запись
//     (асинхронно: запрос клиента НЕ ждёт сети до воркера);
//   - «записи нет» (known=false) — это НЕ «файла нет». Если каталога нет вовсе,
//     выбор работает как раньше (любой healthy узел): отсутствие телеметрии не
//     должно ломать рабочий стенд.
const (
	// DefaultModelCatalogRefreshSec — период перечитывания списка файлов на диске.
	//
	// R93 (2026-10-09): 300 → 60. Воркер теперь и сам пересканирует каталог по TTL
	// (CPPWORKER_MODELS_RESCAN_SEC, default 30 с), а балансеру нужно это заметить:
	// при 300 с удалённая модель жила в WebUI до 5 минут, что и выглядело как
	// «призраки». 60 с — компромисс: файловый листинг дешёвый, а задержка
	// появления/исчезновения модели в WebUI ограничена ~1.5 минутами.
	DefaultModelCatalogRefreshSec = 60

	// EnvModelCatalogRefreshSec — переопределение периода, секунды (0 = выключить).
	EnvModelCatalogRefreshSec = "LB_MODEL_CATALOG_REFRESH_SEC"

	// modelCatalogFetchTimeout — таймаут опроса воркера (файловый листинг быстрый:
	// fs.ReadDir без чтения метаданных модели).
	modelCatalogFetchTimeout = 10 * time.Second
)

// ModelCatalogRefreshInterval — период фонового обновления каталога (экспорт для
// админ-API: оператор должен видеть, с какой периодичностью балансер вообще
// проверяет наличие моделей на диске).
func ModelCatalogRefreshInterval() time.Duration { return modelCatalogRefreshInterval() }

// modelCatalogRefreshInterval — период обновления каталога из окружения.
//
// LB_MODEL_CATALOG_REFRESH_SEC:
//   - пусто        → DefaultModelCatalogRefreshSec (60 с);
//   - 0 или меньше → 0 = каталог не обновляется автоматически (выбор бэкенда
//     работает как раньше);
//   - не число     → default + WARN (опечатка в .env не ломает стенд и не прячется).
func modelCatalogRefreshInterval() time.Duration {
	v := strings.TrimSpace(os.Getenv(EnvModelCatalogRefreshSec))
	if v == "" {
		return DefaultModelCatalogRefreshSec * time.Second
	}
	sec, err := strconv.Atoi(v)
	if err != nil {
		logger.Get().Warnw("LB_MODEL_CATALOG_REFRESH_SEC is not a number, using default",
			"value", v, "default_sec", DefaultModelCatalogRefreshSec)
		return DefaultModelCatalogRefreshSec * time.Second
	}
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

// normalizeCatalogModelName — ключ сопоставления имени модели.
//
// Приводим к нижнему регистру, отбрасываем каталог, расширение .gguf и
// пробелы: клиент просит `gemma-4-E4B-it-Q4_K_M`, воркер отдаёт
// `gemma-4-E4B-it-Q4_K_M.gguf` (а в логах встречается и полный путь
// `/app/models/…gguf`) — это одна и та же модель.
func normalizeCatalogModelName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.ToLower(s)
	s = strings.TrimSuffix(s, ".gguf")
	return strings.TrimSpace(s)
}

// backendCatalogEntry — что известно о файлах одного бэкенда.
//
// R93 (2026-10-09): кроме списка храним ИЗМЕНЕНИЯ (added/removed/changedAt) и
// причину недоступности каталога у воркера (dirError). Без этого оператор видел
// только «список стал другим» и не мог отличить «файлы удалили» от «каталог
// отвалился» — ровно та жалоба, из-за которой это и делалось.
type catalogModelMeta struct {
	Name              string
	SizeBytes         int64
	SplitParts        int
	SplitPartsPresent int
	SplitComplete     bool
	Architecture      string
	NLayers           int
	MaxContext        int
	// R900: KV-раскладка из /api/models/files. По ней можно считать KV точно
	// ДО загрузки, а не только процентом от веса.
	KVLayers       int
	KVSlots        int
	KVGlobalLayers int
	KVSWALayers    int
	KVSWAWindow    int
	HeadDimK       int
	HeadDimV       int
	NKvHeads       int
	SWAHeadDim     int
	SWAHeadDimV    int
	SWAKvHeads     int
	KVPlanSource   string
	KVPlanExact    bool
}

// backendCatalogEntry — R900: не только имена, но и размер/шарды.
// Раньше каталог хранил map[string]string, поэтому для незагруженной split-
// модели балансер не мог получить сумму 23 GB + 12 GB и планировал по одному
// файлу. Поля sizeBytes/split* уже отдаёт /api/models/files (R860).
type backendCatalogEntry struct {
	fetchedAt time.Time
	changedAt time.Time
	byName    map[string]string // нормализованное имя → имя у воркера
	meta      map[string]catalogModelMeta
	dirError  string
	names     []string // как у воркера (для API и логов)
	added     []string
	removed   []string
}

// catalogChange — результат обновления снимка: что изменилось и было ли изменение.
type catalogChange struct {
	DirError string
	Added    []string
	Removed  []string
	Changed  bool
}

// modelCatalog — потокобезопасный кэш «какие модели лежат на диске у бэкенда».
//
// Порядок полей — по требованию govet fieldalignment (govet enable-all в
// .golangci.yml): указателесодержащие поля первыми. Начни с sync.RWMutex, и префикс
// указателей вырастет с 8 до 32 байт — CI-линт это ловит (only-new-issues).
type modelCatalog struct {
	byID map[string]*backendCatalogEntry
	mu   sync.RWMutex
}

func newModelCatalog() *modelCatalog {
	return &modelCatalog{byID: make(map[string]*backendCatalogEntry)}
}

// reset — очистить каталог НА МЕСТЕ (под своим мьютексом).
//
// ЗАЧЕМ. Тесты (R96/R493/R552) подменяли указатель `p.modelCatalog = newModelCatalog()`
// и ловили data race: подмена указателя идёт без синхронизации, а фоновый
// поллер в это же время читает `p.modelCatalog` (CI: WARNING: DATA RACE, запись
// в setup_plan_r96_test.go:54, чтение в model_catalog.go:397 из
// `refreshBackendModelCatalog`). Сброс содержимого вместо замены указателя
// убирает саму запись в общий указатель: читатели держат внутренний RWMutex.
func (mc *modelCatalog) reset() {
	if mc == nil {
		return
	}
	mc.mu.Lock()
	mc.byID = make(map[string]*backendCatalogEntry)
	mc.mu.Unlock()
}

// store — записать список файлов бэкенда (ключи нормализуются).
//
// R93: возвращает, ЧТО изменилось по сравнению с предыдущим снимком: добавленные
// и удалённые модели (нормализованные ключи, отсортированы) + признак изменения.
// Первый снимок изменением не считается (было «не знаем» → стало «знаем»).
func (mc *modelCatalog) store(backendID string, names []string, dirError string, now time.Time) catalogChange {
	entries := make([]catalogModelMeta, 0, len(names))
	for _, n := range names {
		entries = append(entries, catalogModelMeta{Name: n})
	}
	return mc.storeEntries(backendID, entries, dirError, now)
}

func (mc *modelCatalog) storeEntries(backendID string, models []catalogModelMeta, dirError string, now time.Time) catalogChange {
	if mc == nil || backendID == "" {
		return catalogChange{}
	}
	entry := &backendCatalogEntry{
		fetchedAt: now,
		byName:    make(map[string]string, len(models)),
		meta:      make(map[string]catalogModelMeta, len(models)),
		names:     make([]string, 0, len(models)),
		dirError:  strings.TrimSpace(dirError),
	}
	for _, m := range models {
		n := strings.TrimSpace(m.Name)
		if n == "" {
			continue
		}
		entry.names = append(entry.names, n)
		if key := normalizeCatalogModelName(n); key != "" {
			entry.byName[key] = n
			m.Name = n
			entry.meta[key] = m
		}
	}

	mc.mu.Lock()
	prev := mc.byID[backendID]
	var change catalogChange
	if prev != nil {
		for key, name := range entry.byName {
			if _, ok := prev.byName[key]; !ok {
				change.Added = append(change.Added, name)
			}
		}
		for key, name := range prev.byName {
			if _, ok := entry.byName[key]; !ok {
				change.Removed = append(change.Removed, name)
			}
		}
		sort.Strings(change.Added)
		sort.Strings(change.Removed)
		change.Changed = len(change.Added) > 0 || len(change.Removed) > 0
		if change.Changed {
			entry.changedAt = now
			entry.added = change.Added
			entry.removed = change.Removed
		} else {
			// Изменений нет — сохраняем последнюю ИСТОРИЮ изменения, чтобы WebUI
			// мог показать «последнее изменение: N минут назад».
			entry.changedAt = prev.changedAt
			entry.added = prev.added
			entry.removed = prev.removed
		}
	}
	entry.dirError = strings.TrimSpace(dirError)
	change.DirError = entry.dirError
	mc.byID[backendID] = entry
	mc.mu.Unlock()
	return change
}

// lookup — есть ли модель на диске бэкенда.
//
// Возвращает (есть, известно, когда снят снимок). Известно=false означает «каталог
// этого бэкенда не опрашивался» — это НЕ «файла нет».
func (mc *modelCatalog) lookup(backendID, model string) (bool, bool, time.Time) {
	if mc == nil || backendID == "" {
		return false, false, time.Time{}
	}
	mc.mu.RLock()
	entry := mc.byID[backendID]
	mc.mu.RUnlock()
	if entry == nil {
		return false, false, time.Time{}
	}
	if model == "" {
		return false, true, entry.fetchedAt
	}
	key := normalizeCatalogModelName(model)
	if key == "" {
		return false, true, entry.fetchedAt
	}
	_, ok := entry.byName[key]
	return ok, true, entry.fetchedAt
}

// lookupMeta — метаданные модели (размер, split) по каталогу бэкенда.
func (mc *modelCatalog) lookupMeta(backendID, model string) (catalogModelMeta, bool, time.Time) {
	if mc == nil || backendID == "" {
		return catalogModelMeta{}, false, time.Time{}
	}
	mc.mu.RLock()
	entry := mc.byID[backendID]
	mc.mu.RUnlock()
	if entry == nil {
		return catalogModelMeta{}, false, time.Time{}
	}
	key := normalizeCatalogModelName(model)
	if key == "" {
		return catalogModelMeta{}, true, entry.fetchedAt
	}
	m, ok := entry.meta[key]
	return m, ok, entry.fetchedAt
}

// resolveModelKeyLocked — ключ метаданных каталога для запрошенного имени.
// Точное имя (после normalizeCatalogModelName) приоритетно; если его нет,
// допускается единственное fuzzy-совпадение (алиас без квантования, например
// "qwen3.8-9b" → "qwen3.8-9b-q4_k_m"). Несколько разных совпадений — это
// неоднозначность, а не повод угадывать и вытеснять чужую модель.
// Вызывается под mc.mu.
func (mc *modelCatalog) resolveModelKeyLocked(model string) (string, bool) {
	key := normalizeCatalogModelName(model)
	if key == "" {
		return "", false
	}
	for _, entry := range mc.byID {
		if entry == nil {
			continue
		}
		if _, ok := entry.meta[key]; ok {
			return key, true
		}
	}
	matched := ""
	for _, entry := range mc.byID {
		if entry == nil {
			continue
		}
		for k := range entry.meta {
			if !modelNameMatches(k, key) {
				continue
			}
			if matched == "" {
				matched = k
				continue
			}
			if matched != k {
				return "", false
			}
		}
	}
	return matched, matched != ""
}

// sizeForModel — максимальный известный размер полного артефакта среди
// бэкендов. Для split-модели /api/models/files уже отдаёт сумму shards
// (R860), поэтому здесь нельзя брать размер первого файла.
func (mc *modelCatalog) sizeForModel(model string) (int64, bool) {
	return mc.sizeForModelEligible(model, nil)
}

// sizeForModelEligible — R1210: геометрия не должна браться с disabled-узла.
func (mc *modelCatalog) sizeForModelEligible(model string, excluded map[string]bool) (int64, bool) {
	if mc == nil {
		return 0, false
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	key, ok := mc.resolveModelKeyLocked(model)
	if !ok {
		return 0, false
	}
	var best int64
	known := false
	for id, entry := range mc.byID {
		if excluded[id] {
			continue
		}
		if entry == nil {
			continue
		}
		m, ok := entry.meta[key]
		if !ok || m.SizeBytes <= 0 {
			continue
		}
		if m.SplitParts > 1 && !m.SplitComplete {
			// Неполный набор: размер известен, но грузить нельзя. Возвращаем
			// сумму для честного отказа/fit, полноту проверит отдельный предикат.
			known = true
			if m.SizeBytes > best {
				best = m.SizeBytes
			}
			continue
		}
		known = true
		if m.SizeBytes > best {
			best = m.SizeBytes
		}
	}
	return best, known
}

// kvPlanForModelR900 — раскладка KV из каталога в форме cppbackend.KVPlan.
// Нужна для точного KV до первой загрузки. ok=false, если воркер не отдал
// kv_plan_source/kv_layers (старый образ/нет метаданных).
func (mc *modelCatalog) kvPlanForModelR900(model string) (cppbackend.KVPlan, bool) {
	return mc.kvPlanForModelR900Eligible(model, nil)
}

func (mc *modelCatalog) kvPlanForModelR900Eligible(model string, excluded map[string]bool) (cppbackend.KVPlan, bool) {
	if mc == nil {
		return cppbackend.KVPlan{}, false
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	key, ok := mc.resolveModelKeyLocked(model)
	if !ok {
		return cppbackend.KVPlan{}, false
	}
	for id, entry := range mc.byID {
		if excluded[id] {
			continue
		}
		if entry == nil {
			continue
		}
		m, ok := entry.meta[key]
		if !ok || m.KVPlanSource == "" || m.KVLayers <= 0 {
			continue
		}
		return cppbackend.KVPlan{
			GlobalLayers:   m.KVGlobalLayers,
			GlobalHeadDim:  m.HeadDimK,
			GlobalHeadDimV: m.HeadDimV,
			GlobalKVHeads:  m.NKvHeads,
			SWALayers:      m.KVSWALayers,
			SWAWindow:      m.KVSWAWindow,
			SWAHeadDim:     m.SWAHeadDim,
			SWAHeadDimV:    m.SWAHeadDimV,
			SWAKVHeads:     m.SWAKvHeads,
			Exact:          m.KVPlanExact,
			Source:         m.KVPlanSource,
			Slots:          m.KVSlots,
		}, true
	}
	return cppbackend.KVPlan{}, false
}

// layersForModel — число слоёв из каталога (нужно для явного partial-plan).
func (mc *modelCatalog) layersForModel(model string) (int, bool) {
	return mc.layersForModelEligible(model, nil)
}

func (mc *modelCatalog) layersForModelEligible(model string, excluded map[string]bool) (int, bool) {
	if mc == nil {
		return 0, false
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	key, ok := mc.resolveModelKeyLocked(model)
	if !ok {
		return 0, false
	}
	for id, entry := range mc.byID {
		if excluded[id] {
			continue
		}
		if entry == nil {
			continue
		}
		if m, ok := entry.meta[key]; ok && m.NLayers > 0 {
			return m.NLayers, true
		}
	}
	return 0, false
}

// splitInfoForModel — части split-GGUF для наблюдаемости R900 (R975).
// parts=0 означает, что модель не split или метаданных нет.
func (mc *modelCatalog) splitInfoForModel(model string) (parts, present int, complete bool) {
	if mc == nil {
		return 0, 0, true
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	key := normalizeCatalogModelName(model)
	for _, entry := range mc.byID {
		if entry == nil {
			continue
		}
		m, ok := entry.meta[key]
		if !ok || m.SplitParts <= 1 {
			continue
		}
		return m.SplitParts, m.SplitPartsPresent, m.SplitComplete
	}
	return 0, 0, true
}

func (mc *modelCatalog) splitCompleteForModel(model string) bool {
	if mc == nil {
		return false
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	key := normalizeCatalogModelName(model)
	for _, entry := range mc.byID {
		if entry == nil {
			continue
		}
		m, ok := entry.meta[key]
		if !ok || m.SplitParts <= 1 {
			continue
		}
		if !m.SplitComplete {
			return false
		}
	}
	return true
}

// stale — нужен ли бэкенду новый снимок (нет записи или она старше interval).
func (mc *modelCatalog) stale(backendID string, interval time.Duration, now time.Time) bool {
	if interval <= 0 {
		return false
	}
	if mc == nil {
		return false
	}
	mc.mu.RLock()
	entry := mc.byID[backendID]
	mc.mu.RUnlock()
	if entry == nil {
		return true
	}
	return now.Sub(entry.fetchedAt) > interval
}

// drop — забыть бэкенд (запись удалена или перестала быть llama.cpp).
func (mc *modelCatalog) drop(backendID string) {
	if mc == nil || backendID == "" {
		return
	}
	mc.mu.Lock()
	delete(mc.byID, backendID)
	mc.mu.Unlock()
}

// snapshot — копия каталога для админ-API (backendID → файлы + возраст снимка).
func (mc *modelCatalog) snapshot() map[string]ModelCatalogSnapshot {
	out := make(map[string]ModelCatalogSnapshot)
	if mc == nil {
		return out
	}
	now := time.Now()
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	for id, entry := range mc.byID {
		if entry == nil {
			continue
		}
		out[id] = ModelCatalogSnapshot{
			Files:     append([]string{}, entry.names...),
			FetchedAt: entry.fetchedAt,
			ChangedAt: entry.changedAt,
			Added:     append([]string{}, entry.added...),
			Removed:   append([]string{}, entry.removed...),
			DirError:  entry.dirError,
			AgeSec:    int(now.Sub(entry.fetchedAt).Seconds()),
		}
	}
	return out
}

// ModelCatalogSnapshot — снимок каталога одного бэкенда (для JSON-ответа).
//
// Порядок полей — time.Time, затем срезы, затем скаляры (govet fieldalignment).
type ModelCatalogSnapshot struct {
	FetchedAt time.Time `json:"fetchedAt"`
	ChangedAt time.Time `json:"changedAt,omitempty"`
	DirError  string    `json:"dirError,omitempty"`
	Files     []string  `json:"files"`
	Added     []string  `json:"added,omitempty"`
	Removed   []string  `json:"removed,omitempty"`
	AgeSec    int       `json:"ageSec"`
}

// catalogHTTPClient — клиент опроса листинга файлов (короткий таймаут: это
// fs.ReadDir, а не генерация; висящий воркер не должен задерживать обновление).
var catalogHTTPClient = &http.Client{Timeout: modelCatalogFetchTimeout}

// backendEndpointSnapshot — базовый URL воркера и токен, снятые ПОД p.mu+state.mu.
//
// ПОЧЕМУ НЕ p.GetBackend + p.getBackendBaseURL. p.mu защищает только КАРТУ
// бэкендов, а поля самой структуры пишутся под p.mu/state.mu (см. GetAllBackends и
// UpdateBackend): прямое разыменование указателя из GetBackend вне блокировки —
// гонка. Живой случай (ловится `go test -race ./internal/api`): фоновое обновление
// каталога читало Host/CppWorkerPort/CppWorkerApiToken, пока heartbeat вызывал
// UpdateBackend и перезаписывал структуру — DATA RACE в
// fetchBackendModelCatalog → getBackendBaseURL.
func (p *Proxy) backendEndpointSnapshot(backendID string) (base, token string, ok bool) {
	p.mu.RLock()
	state, exists := p.backends[backendID]
	if !exists || state == nil || state.Backend == nil {
		p.mu.RUnlock()
		return "", "", false
	}
	state.mu.Lock()
	host := state.Backend.Host
	token = state.Backend.CppWorkerApiToken
	port := p.getBackendPort(state.Backend)
	state.mu.Unlock()
	p.mu.RUnlock()

	if host == "" || port <= 0 {
		return "", "", false
	}
	return fmt.Sprintf("http://%s:%d", host, port), token, true
}

// fetchBackendModelCatalog — прочитать список файлов (и алиасов) у воркера.
//
// R93: вместе со списком возвращаем dirError воркера — «каталог моделей
// недоступен» (удалённый bind-mount, отвалившийся том). Это НЕ то же самое, что
// «моделей нет»: список в обоих случаях пуст, а причина видна только здесь.
func (p *Proxy) fetchBackendModelCatalog(ctx context.Context, backendID string) ([]catalogModelMeta, string, error) {
	base, token, ok := p.backendEndpointSnapshot(backendID)
	if !ok {
		return nil, "", fmt.Errorf("backend %q not found or has no reachable endpoint", backendID)
	}
	url := base + "/api/models/files"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	// Токен воркера — если он у записи есть (cppworker с включенной auth).
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("X-API-Token", tok)
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := catalogHTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var doc struct {
		Files []struct {
			Name              string `json:"name"`
			SizeBytes         int64  `json:"sizeBytes"`
			SplitParts        int    `json:"splitParts"`
			SplitPartsPresent int    `json:"splitPartsPresent"`
			SplitComplete     bool   `json:"splitComplete"`
			Architecture      string `json:"architecture"`
			NLayers           int    `json:"nLayers"`
			KVLayers          int    `json:"kv_layers"`
			KVSlots           int    `json:"kv_slots"`
			KVGlobalLayers    int    `json:"kv_global_layers"`
			KVSWALayers       int    `json:"kv_swa_layers"`
			KVSWAWindow       int    `json:"kv_swa_window"`
			KVPlanSource      string `json:"kv_plan_source"`
			KVPlanExact       bool   `json:"kv_plan_exact"`
			HeadDimK          int    `json:"head_dim_k"`
			HeadDimV          int    `json:"head_dim_v"`
			NKvHeads          int    `json:"n_kv_heads"`
			SWAHeadDim        int    `json:"head_dim_swa"`
			SWAHeadDimV       int    `json:"head_dim_swa_v"`
			SWAKvHeads        int    `json:"n_kv_heads_swa"`
			MaxContext        int    `json:"maxContext"`
			Capabilities      struct {
				Architecture string `json:"architecture"`
				NLayers      int    `json:"nLayers"`
				KVLayers     int    `json:"kvLayers"`
				MaxContext   int    `json:"maxContext"`
			} `json:"capabilities"`
		} `json:"files"`
		Aliases []struct {
			Name      string `json:"name"`
			SizeBytes int64  `json:"sizeBytes"`
		} `json:"aliases"`
		DirError string `json:"dirError"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, "", fmt.Errorf("decode /api/models/files: %w", err)
	}

	models := make([]catalogModelMeta, 0, len(doc.Files)+len(doc.Aliases))
	for _, f := range doc.Files {
		n := strings.TrimSpace(f.Name)
		if n == "" {
			continue
		}
		arch, layers := f.Architecture, f.NLayers
		if arch == "" {
			arch = f.Capabilities.Architecture
		}
		if layers == 0 {
			layers = f.Capabilities.NLayers
		}
		models = append(models, catalogModelMeta{
			Name:              n,
			SizeBytes:         f.SizeBytes,
			SplitParts:        f.SplitParts,
			SplitPartsPresent: f.SplitPartsPresent,
			SplitComplete:     f.SplitComplete,
			Architecture:      arch,
			NLayers:           layers,
			KVLayers:          f.KVLayers,
			KVSlots:           f.KVSlots,
			KVGlobalLayers:    f.KVGlobalLayers,
			KVSWALayers:       f.KVSWALayers,
			KVSWAWindow:       f.KVSWAWindow,
			KVPlanSource:      f.KVPlanSource,
			KVPlanExact:       f.KVPlanExact,
			HeadDimK:          f.HeadDimK,
			HeadDimV:          f.HeadDimV,
			NKvHeads:          f.NKvHeads,
			SWAHeadDim:        f.SWAHeadDim,
			SWAHeadDimV:       f.SWAHeadDimV,
			SWAKvHeads:        f.SWAKvHeads,
			MaxContext:        f.Capabilities.MaxContext,
		})
	}
	for _, a := range doc.Aliases {
		n := strings.TrimSpace(a.Name)
		if n == "" {
			continue
		}
		models = append(models, catalogModelMeta{Name: n, SizeBytes: a.SizeBytes})
	}
	return models, strings.TrimSpace(doc.DirError), nil
}

// refreshBackendModelCatalog — обновить каталог одного бэкенда.
func (p *Proxy) refreshBackendModelCatalog(backendID string) {
	if p == nil || p.modelCatalog == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), modelCatalogFetchTimeout)
	defer cancel()

	models, dirErr, err := p.fetchBackendModelCatalog(ctx, backendID)
	if err != nil {
		// Не ошибка уровня стенда: воркер мог моргнуть на reload. Каталог
		// остаётся прежним, следующий цикл попробует снова.
		logger.Get().Debugw("model catalog: fetch failed", "backend", backendID, "error", err)
		return
	}
	change := p.modelCatalog.storeEntries(backendID, models, dirErr, time.Now())
	if change.Changed {
		// R93: изменение инвентаря фиксируем явно — в лог и в EventBus (колокольчик
		// и recent-errors в WebUI). Оператор узнаёт, что модели появились/исчезли,
		// без похода по воркерам и без перезапуска контейнеров.
		logger.Get().Infow("model catalog changed",
			"backend", backendID, "added", change.Added, "removed", change.Removed,
			"files", len(models))
		p.publishModelInventoryChanged(backendID, change, len(models))
	} else {
		logger.Get().Debugw("model catalog refreshed",
			"backend", backendID, "files", len(models), "dir_error", dirErr)
	}
	if dirErr != "" {
		logger.Get().Warnw("model catalog: worker reports models dir unavailable",
			"backend", backendID, "dir_error", dirErr)
	}
}

// publishModelInventoryChanged — уведомление об изменении инвентаря моделей.
//
// Дедупликация по составу изменения: повторные снимки с тем же дифом не спамят
// (каталог обновляется каждые LB_MODEL_CATALOG_REFRESH_SEC).
func (p *Proxy) publishModelInventoryChanged(backendID string, change catalogChange, total int) {
	if p == nil {
		return
	}
	key := "model_inventory_changed|" + strings.Join(change.Added, ",") + "|" + strings.Join(change.Removed, ",")
	msg := "Изменён состав моделей на диске: " + backendID
	if len(change.Added) > 0 {
		msg += ", добавлено: " + strings.Join(change.Added, ", ")
	}
	if len(change.Removed) > 0 {
		msg += ", удалено: " + strings.Join(change.Removed, ", ")
	}
	severity := types.SeverityInfo
	if len(change.Removed) > 0 && len(change.Added) == 0 {
		severity = types.SeverityWarning
	}
	p.publishLoadFailureEventDeduped(backendID, key, severity, msg, map[string]interface{}{
		"event_kind":      "model_inventory_changed",
		"backend":         backendID,
		"added":           change.Added,
		"removed":         change.Removed,
		"files_total":     total,
		"catalog_refresh": EnvModelCatalogRefreshSec,
	})
}

// refreshStaleModelCatalogs — обновить каталоги бэкендов, у которых снимок протух.
//
// Вызывается из poller'а метрик (свой интервал poll'а — 30 с) и после регистрации
// бэкенда. Тяжёлая часть (сеть) — по одному запросу на бэкенд; при выключенном
// LB_MODEL_CATALOG_REFRESH_SEC (0) не делает ничего.
func (p *Proxy) refreshStaleModelCatalogs() {
	if p == nil || p.modelCatalog == nil {
		return
	}
	interval := modelCatalogRefreshInterval()
	if interval <= 0 {
		return
	}
	now := time.Now()
	for _, b := range p.GetAllBackends() {
		if normalizeBackendType(b.Type) != types.BackendTypeLlamaCpp {
			continue
		}
		if b.Status != types.StatusHealthy {
			continue
		}
		if !p.modelCatalog.stale(b.ID, interval, now) {
			continue
		}
		p.refreshBackendModelCatalog(b.ID)
	}
}

// BackendModelOnDisk — есть ли модель на диске бэкенда (known=false = «не знаем»).
//
// Экспортировано для админ-API и тестов: диагностика «почему запрос ушёл сюда».
func (p *Proxy) BackendModelOnDisk(backendID, model string) (has bool, known bool) {
	if p == nil || p.modelCatalog == nil {
		return false, false
	}
	has, known, _ = p.modelCatalog.lookup(backendID, model)
	return has, known
}

// presence — «есть ли файл модели на диске узла» вместе с данными для причины
// отказа, ОДНИМ запросом под блокировкой каталога.
//
// Отличие от lookup: возвращает ещё число файлов в снимке и dirError (R93), без
// копирования списка имён — этим пользуется построение почему-в-очереди
// (backendRejectionsR460), где на каждый бэкенд нужны только числа.
//
// Три состояния, и это ТРИ РАЗНЫХ ответа оператору:
//   - known=false            — снимка нет (узел не опрашивался): не знаем;
//   - known=true, dirError≠"" — каталог узла недоступен (отвалился bind-mount):
//     файл мог быть, поэтому «файла нет» здесь — ложь;
//   - known=true, dirError="" — список прочитан: has решает по нормализованному
//     имени (регистр, путь, .gguf — см. normalizeCatalogModelName).
func (mc *modelCatalog) presence(backendID, model string) (has, known bool, files int, dirError string, ageSec int) {
	if mc == nil || backendID == "" {
		return false, false, 0, "", 0
	}
	mc.mu.RLock()
	entry := mc.byID[backendID]
	if entry == nil {
		mc.mu.RUnlock()
		return false, false, 0, "", 0
	}
	files = len(entry.names)
	dirError = entry.dirError
	ageSec = int(time.Since(entry.fetchedAt).Seconds())
	if key := normalizeCatalogModelName(model); key != "" {
		_, has = entry.byName[key]
	}
	mc.mu.RUnlock()
	return has, true, files, dirError, ageSec
}

// backendCatalogPresenceR493 — presence через прокси (nil-safe).
//
// R493 (долги 11a/11b): причина «модель не загружена» ничего не говорила о том,
// УСТРАНИМА ли загрузка на этом узле. Каталог отвечает на это, но молчал.
func (p *Proxy) backendCatalogPresenceR493(backendID, model string) (has, known bool, files int, dirError string, ageSec int) {
	if p == nil {
		return false, false, 0, "", 0
	}
	return p.modelCatalog.presence(backendID, model)
}

// modelFileKnownSomewhereUnderLockR1120 — подтверждён ли файл модели хотя бы на
// одном узле по каталогу. Вызывающий обязан держать p.mu (RLock/Lock): карта
// p.backends читается без дополнительного захвата, каталог берёт свой замок.
func (p *Proxy) modelFileKnownSomewhereUnderLockR1120(model string) bool {
	if p == nil || model == "" {
		return false
	}
	for id := range p.backends {
		if has, known, _, dirErr, _ := p.backendCatalogPresenceR493(id, model); known && dirErr == "" && has {
			return true
		}
	}
	return false
}

// modelFileKnownAbsentUnderLockR1120 — каталог узла прочитан без ошибки и файла
// там нет. Неопрошенный каталог и dirError отвечают false: это не доказательство
// отсутствия файла. Вызывающий обязан держать p.mu.
func (p *Proxy) modelFileKnownAbsentUnderLockR1120(backendID, model string) bool {
	if p == nil || model == "" {
		return false
	}
	has, known, _, dirErr, _ := p.backendCatalogPresenceR493(backendID, model)
	return known && dirErr == "" && !has
}

// ModelCatalogSnapshot — снимок каталога по всем бэкендам (админ-API).
func (p *Proxy) ModelCatalogSnapshot() map[string]ModelCatalogSnapshot {
	if p == nil || p.modelCatalog == nil {
		return map[string]ModelCatalogSnapshot{}
	}
	return p.modelCatalog.snapshot()
}

// RefreshModelCatalogNow — принудительное обновление каталога (админ-API, тесты).
//
// Работает и при LB_MODEL_CATALOG_REFRESH_SEC=0: это явный запрос оператора, а не
// фоновая активность.
func (p *Proxy) RefreshModelCatalogNow() map[string]ModelCatalogSnapshot {
	if p == nil || p.modelCatalog == nil {
		return map[string]ModelCatalogSnapshot{}
	}
	for _, b := range p.GetAllBackends() {
		if normalizeBackendType(b.Type) != types.BackendTypeLlamaCpp {
			continue
		}
		if b.Status == types.StatusOffline {
			continue
		}
		p.refreshBackendModelCatalog(b.ID)
	}
	return p.modelCatalog.snapshot()
}

// findLeastLoadedBackendWithModelOnDisk — наименее загруженный healthy узел,
// у которого ФАЙЛ модели есть на диске (по каталогу).
//
// Нужен там, где модель не загружена ни на одном узле: без этой проверки выбор
// падал на «первый healthy» и запрос уходил на узел с пустым каталогом (503
// model_not_found). Узлы, каталог которых не опрошен, кандидатами не становятся —
// за них отвечает прежний fallback, поэтому отсутствие каталога поведение не
// меняет.
func (p *Proxy) findLeastLoadedBackendWithModelOnDisk(modelName string, allowedTypes []types.BackendType) string {
	return p.findLeastLoadedOnDisk(modelName, allowedTypes, nil, false)
}

// findLeastLoadedBackendWithModelOnDiskForColdStart — R554 (F8-хвост): то же, но
// для ХОЛОДНОГО СТАРТА (этап 3c селектора), где выбор означает «сейчас сюда
// поедет ЗАГРУЗКА модели». Поэтому добавлены два фильтра, которых нет у переезда:
//
//   - СВОБОДНЫЙ СЛОТ: без него выбирался узел, где модель уже некуда поставить, и
//     загрузка вставала в очередь сама к себе;
//   - VRAM-FIT: модель должна влезать в СВОБОДНУЮ VRAM (тот же расчёт, что у 3b —
//     `vramFitSlack`), иначе загрузка падает по памяти либо вытесняет живую копию.
//
// У переезда и failover остаётся прежняя функция: там «свободный слот» не
// обязателен (слот освобождается вместе с упавшим узлом), и менять это поведение
// в этой правке нельзя.
func (p *Proxy) findLeastLoadedBackendWithModelOnDiskForColdStart(modelName string, allowedTypes []types.BackendType) string {
	return p.findLeastLoadedOnDisk(modelName, allowedTypes, nil, true)
}

// findLeastLoadedBackendWithModelOnDiskExcluding — то же, но с исключением узлов
// (переезд с упавшего бэкенда: свою же копию повторно не выбираем).
func (p *Proxy) findLeastLoadedBackendWithModelOnDiskExcluding(modelName string, exclude map[string]bool) string {
	return p.findLeastLoadedOnDisk(modelName, []types.BackendType{types.BackendTypeLlamaCpp}, exclude, false)
}

func (p *Proxy) findLeastLoadedOnDisk(modelName string, allowedTypes []types.BackendType, exclude map[string]bool, coldStart bool) string {
	if p == nil || modelName == "" || p.modelCatalog == nil {
		return ""
	}
	p.mu.RLock()
	unlocked := false
	defer func() {
		if !unlocked {
			p.mu.RUnlock()
		}
	}()
	// R908.2: список допущенных кандидатов собирается для shadow-замера и
	// on-политики только на холодном старте. Снимаем p.mu перед записью в лог
	// (после выбора), чтобы потенциально долгий лог не шёл под корневым локом.
	placementMode := potentialPlacementModeR908()
	var eligibleForShadow []string
	var tiedForSoft []string

	// needMB — сколько свободной VRAM нужно модели (только для холодного старта).
	needMB := 0.0
	if coldStart {
		if sizeBytes := p.getModelSizeBytes(modelName); sizeBytes > 0 {
			needMB = float64(sizeBytes) / (1024 * 1024) * vramFitSlack
		}
	}

	interval := modelCatalogRefreshInterval()
	var bestBackendID string
	var bestLoadRatio float64 = 2.0
	var bestScore float64
	stale := false

	for id, state := range p.backends {
		if state == nil || state.Backend == nil {
			continue
		}
		if exclude[id] {
			continue
		}
		// R304: «на этом узле есть файл модели» — ещё не «здесь можно загрузить».
		// Файл лежит и на доноре, но его VRAM занята слоями модели мастера:
		// загрузка туда падает по памяти либо вытесняет мастера.
		if p.cannotHostModelR304(id) {
			continue
		}
		if backendDisabledGloballyState(state) {
			continue
		}
		if !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowedTypes) {
			continue
		}
		if state.Backend.Status != types.StatusHealthy {
			continue
		}
		has, known, fetchedAt := p.modelCatalog.lookup(id, modelName)
		if !known || !has {
			continue
		}
		if interval > 0 && time.Since(fetchedAt) > interval {
			stale = true
		}
		if !p.checkResourceLimitsLocked(id) {
			continue
		}
		// R554 (F8-хвост): холодный старт — только узлы, где модель влезает в
		// СВОБОДНУЮ VRAM (тот же расчёт, что у 3b). Без этого 3c выбирал узел, на
		// который загрузка не встанет по памяти.
		//
		// ВАЖНО (R284): здесь держится `p.mu.RLock`, поэтому вызывать
		// `hasFreeSlotNowR493`/`canAcceptRequest` НЕЛЬЗЯ — они берут p.mu повторно,
		// а рекурсивный RLock в sync.RWMutex не рекурсивен: второй RLock не
		// выдаётся никогда, если между ними встал писатель (живое зависание,
		// ради которого заведён lock_deadlock_r284_test). Слот считается по уже
		// прочитанным `active`/`maxReqs` ниже, а VRAM — только под metricsMgr.mu.
		if coldStart && needMB > 0 {
			if freeMB, known := p.backendVramFreeMB(id); known && float64(freeMB) < needMB {
				ramAllowed := false
				if ramFree, ramKnown := p.backendRamFreeCachedR995(id); ramKnown {
					if mmap, _ := p.modelMmapPossibleR787(id, modelName); mmap {
						ramAllowed, _ = ramFallbackAllowsFromMetricsR994(
							needMB, float64(freeMB), uint64(ramFree), mmap)
					}
				}
				if ramAllowed {
					if logger.Get() != nil {
						logger.Get().Debugw("R994: холодный старт — RAM-fallback вместо VRAM",
							"backend", id, "model", modelName,
							"need_mb", int(needMB), "free_mb", freeMB)
					}
				} else {
					if logger.Get() != nil {
						logger.Get().Debugw("R554: холодный старт — узел пропущен по VRAM",
							"backend", id, "model", modelName,
							"need_mb", int(needMB), "free_mb", freeMB)
					}
					continue
				}
			}
		}
		state.mu.Lock()
		active := state.ActiveReqs
		maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
		state.mu.Unlock()
		if maxReqs <= 0 {
			continue
		}
		// R554: свободный слот для ХОЛОДНОГО СТАРТА — по той же трактовке числа
		// вместимости, что у допуска запроса (R501: 0 = не задано, -1 = без лимита).
		if coldStart {
			if cap := types.CapacityFromValueR501(maxReqs); cap.Known && !cap.Unlimited && active >= cap.Value {
				continue
			}
		}
		if coldStart && (placementMode == potentialPlacementShadowR908 || placementMode == potentialPlacementOnR908) {
			eligibleForShadow = append(eligibleForShadow, id)
		}
		loadRatio := float64(active) / float64(maxReqs)
		score := p.calculateScore(id)
		if bestBackendID == "" || loadRatio < bestLoadRatio {
			bestBackendID, bestLoadRatio, bestScore = id, loadRatio, score
			tiedForSoft = []string{id}
			continue
		}
		if loadRatio == bestLoadRatio {
			if score > bestScore {
				bestBackendID, bestScore = id, score
				tiedForSoft = []string{id}
			} else if score == bestScore {
				tiedForSoft = append(tiedForSoft, id)
				if id < bestBackendID {
					bestBackendID = id
				}
			}
		}
	}

	if stale && bestBackendID != "" {
		// Снимок протух — обновляем в фоне, но решение принимаем по тому, что
		// есть: ждать сеть в горячем пути выбора нельзя.
		go p.refreshStaleModelCatalogs()
	}
	p.mu.RUnlock()
	unlocked = true
	if coldStart && bestBackendID != "" && placementMode == potentialPlacementSoftR908 && len(tiedForSoft) > 1 {
		if recommended, ok := p.potentialSoftTieBreakR908(modelName, tiedForSoft); ok && recommended != bestBackendID {
			p.logPotentialPlacementSoftR908(modelName, bestBackendID, recommended, tiedForSoft)
			bestBackendID = recommended
		}
	}
	if coldStart && bestBackendID != "" && placementMode == potentialPlacementOnR908 && len(eligibleForShadow) > 1 {
		if recommended, ok := p.potentialRecommendationR908(modelName, eligibleForShadow); ok && recommended != bestBackendID {
			p.logPotentialPlacementOnR908(modelName, bestBackendID, recommended, eligibleForShadow)
			bestBackendID = recommended
		}
	}
	if coldStart && placementMode == potentialPlacementShadowR908 && bestBackendID != "" && len(eligibleForShadow) > 0 {
		p.logPotentialPlacementShadowR908(modelName, bestBackendID, p.placementCandidatesByIDR908(eligibleForShadow))
	}
	return bestBackendID
}
