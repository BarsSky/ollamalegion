// exact_prompt_tokens.go — R473 (2026-11-06): preflight спрашивает ТОЧНОЕ
// число токенов промпта у токенизатора модели, а не только у эвристики.
//
// ЗАЧЕМ. Вся оконная арифметика балансера стоит на `pkg/tokencount` — оценке по
// символам. Живые измерения на этом стенде: эвристика давала 49731 при реальных
// 9816, 36601 при реальных ~20.7k (Cline считает по нашему же usage) — завышение
// 1.8–5×. Из завышенного числа рождались: отказы 413 (до R466), отменённый рост
// окна (до R472) и перезагрузки модели на окно БОЛЬШЕ нужного (после R472:
// грузили 40960 там, где хватало ~33k).
//
// Токенизатор есть только в воркере, а с R467 он отдаёт его наружу:
//
//	POST /api/tokenize {"model": "...", "text": "..."} →
//	{tokens, source: "tokenizer"|"estimate", model_loaded, notice}
//
// Здесь это используется так: мета запроса несёт ТОТ ЖЕ текст, который пошёл в
// эвристику (плюс сериализованные tools[], потому что они реально занимают место
// в промпте), мы отправляем его на бэкенд, где модель загружена, и при
// source=="tokenizer" заменяем оценку точным числом + небольшим запасом на
// системную преамбулу шаблона.
//
// ЧЕГО НЕ ДЕЛАЕМ:
//   - не трогаем эвристику и калибровку: они остаются фолбэком (модель не
//     загружена, воркер недоступен, таймаут, старый воркер без /api/tokenize);
//   - не обучаем калибровку по точному числу — иначе две оценки начнут
//     «подгонять» друг друга;
//   - не ходим в сеть на мелких промптах: там завышение не влияет на решения,
//     а лишний запрос на горячем пути не нужен.
package balancer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// exactTokensSwitchEnvR473 — рубильник. По умолчанию ВКЛЮЧЁН: именно он убирает
// завышение, из-за которого модель грузится на лишнее окно.
const exactTokensSwitchEnvR473 = "LB_PREFLIGHT_EXACT_TOKENS"

// exactTokensMinSampleR473 — ниже этого размера образца (в байтах) точность не
// влияет на решения: 4 КБ ≈ 1–2k токенов, а пороги окон начинаются с 2–16k.
const exactTokensMinSampleR473 = 4096

// exactTokensTimeoutR473 — предел на ПЕРВЫЙ вызов токенизатора. Это горячий
// путь, поэтому он короткий.
//
// R493-12c (2026-11-16): раньше на таймауте молча оставались с оценкой — и
// решение о росте окна считалось по ней. Живой факт: оценка/факт = 1.917…2.010
// (40 измерений), из-за чего запрос с 93 891 фактическими токенами получил 503
// и перезагрузку 27B на A10 (needed=184100 против реальных 97987). Поэтому
// таймаут теперь (а) настраиваемый, (б) при нём делается ОДИН повтор с
// увеличенным лимитом: лишние секунды дешевле перезагрузки модели.
var exactTokensTimeoutR473 = 1500 * time.Millisecond

// exactTokensRetryTimeoutR473 — предел на повтор после таймаута.
var exactTokensRetryTimeoutR473 = 6 * time.Second

// exactTokensFallbackWarnEveryR493 — как часто писать warn «остались с оценкой».
// Один и тот же повод повторяется на каждом запросе, а warn должен означать
// проблему, а не быть фоном (та же причина, что у долга 12m).
const exactTokensFallbackWarnEveryR493 = time.Minute

// exactTokensOverheadTokensR473 — запас на то, чего нет в образце: системная
// преамбула, служебные токены шаблона, разделители ролей.
const exactTokensOverheadTokensR473 = 32

// exactTokensEnabledR473 — включён ли точный подсчёт (значение по умолчанию — да).
func exactTokensEnabledR473() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(exactTokensSwitchEnvR473)))
	switch v {
	case "", "1", "true", "yes", "on", "auto":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		logger.Get().Warnw("LB_PREFLIGHT_EXACT_TOKENS: неизвестное значение, оставляю включённым",
			"value", v)
		return true
	}
}

// tokenizeResponseR473 — ответ воркера (R467), только нужные поля.
// Порядок полей — под fieldalignment (govet): указатели впереди, числа и bool
// после. На JSON не влияет (имена заданы тегами).
type tokenizeResponseR473 struct {
	Source      string `json:"source"`
	Tokens      int    `json:"tokens"`
	ModelLoaded bool   `json:"model_loaded"`
}

// exactTokensCacheTTLR473 — сколько живёт запомненный подсчёт.
//
// Зачем кэш вообще. Мету запроса собирают ДВА пути одного запроса (guard роста и
// preflight), и живой прогон показал два одинаковых вызова токенизатора на один
// запрос: `точный подсчёт токенизатором` дважды с одинаковыми числами. Плюс
// клиенты-ретраи (Cline после 503 «retry in 60 s») присылают ТО ЖЕ тело — второй
// вызов бесполезен: текст не изменился.
const exactTokensCacheTTLR473 = 2 * time.Minute

// exactTokensCacheMaxR473 — предел записей: кэш живёт в процессе, и без предела
// он превратился бы в утечку памяти на длинной сессии.
const exactTokensCacheMaxR473 = 128

type exactTokensCacheEntryR473 struct {
	at time.Time
	// seq — порядковый номер записи. Вытесняем по нему, а не по времени:
	// разрешение time.Now() на Windows ~1 мс, и десятки записей получают
	// ОДИНАКОВУЮ метку — «самая старая» по времени тогда выбирается случайно
	// (порядок обхода map), и вытеснение перестаёт быть вытеснением.
	seq    uint64
	tokens int
}

var (
	exactTokensCacheMu   sync.Mutex
	exactTokensCacheData = map[string]exactTokensCacheEntryR473{}
	exactTokensSeqR473   uint64
	// exactTokensInflightR473 — подсчёты, которые ИДУТ ПРЯМО СЕЙЧАС.
	//
	// ЗАЧЕМ. Живая проверка показала ДВА вызова токенизатора с разницей 0.8 мс
	// при HTTP-времени 1–2 мс: мету одного запроса собирают два пути (guard роста
	// и preflight) ПАРАЛЛЕЛЬНО, оба промахиваются по кэшу и оба идут в воркер.
	// Кэш помогает только последовательным вызовам, поэтому второй участник ждёт
	// результат первого (single-flight), а не дублирует работу.
	exactTokensInflightR473 = map[string]*exactInflightR473{}
)

// exactInflightR473 — один идущий подсчёт; остальные участники ждут done.
type exactInflightR473 struct {
	done   chan struct{}
	tokens int
	ok     bool
}

// exactTokensKeyR473 — ключ кэша: модель + хэш образца.
//
// Хэш sha256, а не «первые N байт»: цена (≈0.2 мс на 67 КБ) несопоставима с
// HTTP-вызовом, а совпадение ключа у РАЗНЫХ текстов дало бы чужое число токенов
// и, как следствие, неверное окно. Ключ по модели обязателен: у разных моделей
// словари разные.
func exactTokensKeyR473(model, sample string) string {
	sum := sha256.Sum256([]byte(sample))
	return model + ":" + hex.EncodeToString(sum[:16])
}

// exactTokensCacheGetR473 — запомненное число, если оно ещё годно.
func exactTokensCacheGetR473(key string) (int, bool) {
	exactTokensCacheMu.Lock()
	defer exactTokensCacheMu.Unlock()
	entry, ok := exactTokensCacheData[key]
	if !ok {
		return 0, false
	}
	if time.Since(entry.at) > exactTokensCacheTTLR473 {
		delete(exactTokensCacheData, key)
		return 0, false
	}
	return entry.tokens, true
}

// exactTokensCachePutR473 — запомнить число, вытеснив самое старое при переполнении.
func exactTokensCachePutR473(key string, tokens int) {
	exactTokensCacheMu.Lock()
	defer exactTokensCacheMu.Unlock()
	if len(exactTokensCacheData) >= exactTokensCacheMaxR473 {
		oldestKey, oldestSeq := "", uint64(0)
		for k, v := range exactTokensCacheData {
			if oldestKey == "" || v.seq < oldestSeq {
				oldestKey, oldestSeq = k, v.seq
			}
		}
		if oldestKey != "" {
			delete(exactTokensCacheData, oldestKey)
		}
	}
	exactTokensSeqR473++
	exactTokensCacheData[key] = exactTokensCacheEntryR473{
		at: time.Now(), seq: exactTokensSeqR473, tokens: tokens,
	}
}

// exactPromptTokensR473 — точное число токенов образца промпта.
//
// Возвращает (tokens, true) только когда его посчитал РЕАЛЬНЫЙ токенизатор
// загруженной модели. Во всех остальных случаях (false) вызывающий остаётся при
// эвристике — это не ошибка, а честный фолбэк.
// sourceR473 — откуда пришло число: "tokenizer" (посчитали сами), "cache"
// (запомнено), "shared" (ждали параллельного участника). Отдельный возврат
// нужен, чтобы НЕ писать Info-строку дважды на один запрос: guard роста и
// preflight собирают мету параллельно, и оба попадают в applyExactPromptTokens.
func (p *Proxy) exactPromptTokensR473(meta *RequestMeta) (tokens int, source string, ok bool) {
	if p == nil || meta == nil || meta.ModelName == "" {
		return 0, "", false
	}
	sample := meta.ExactSampleText
	if len(sample) < exactTokensMinSampleR473 {
		return 0, "", false
	}
	if !exactTokensEnabledR473() {
		return 0, "", false
	}
	key := exactTokensKeyR473(meta.ModelName, sample)
	if cached, ok := exactTokensCacheGetR473(key); ok {
		return cached, "cache", true
	}
	// R473: single-flight. Два пути одного запроса идут ПАРАЛЛЕЛЬНО, поэтому
	// проверки кэша недостаточно: второй участник обязан дождаться первого.
	if tokens, ok, shared := exactTokensJoinOrStartR473(key); shared {
		return tokens, "shared", ok
	}
	total, ok := 0, false
	defer exactTokensPublishR473(key, &total, &ok)

	// R812 (2026-11-30): пробуем НЕСКОЛЬКО бэкендов, а не один.
	//
	// ЖИВОЙ ДЕФЕКТ. backendWithLoadedModelR301 выбирает бэкенд по КЭШУ метрик
	// (loadedPerSeqNCtx), который обновляется поллером раз в ~30 с и на переезде
	// сессии/загрузке может опережать воркер. Один выбранный бэкенд без реально
	// загруженной модели отвечал source=estimate, и балансер писал
	// «reason=no_tokenizer», хотя токенизатор на другом узле в это же время
	// отвечал за 20–80 мс (bundle 12:47: tokens=20989..57130, source=tokenizer).
	// Это не поломка токенизатора, а неверный выбор узла.
	//
	// Теперь: кандидаты по убыванию кэшированного окна, затем остальные
	// llama_cpp-бэкенды (на случай отставания поллера). Первый ответ
	// source=tokenizer принимается; причины отказов всех кандидатов попадают в
	// предупреждение — по ним видно, узел был не загружен или токенизатор не дал
	// числа.
	candidates := p.tokenizeCandidatesR812(meta.ModelName)
	if len(candidates) == 0 {
		return 0, "", false
	}
	n, tokOK, usedBackend, reasons := p.tokenizeAcrossCandidatesR812(candidates, meta.ModelName, sample)
	if tokOK {
		tokenizerHostCachePutR812(meta.ModelName, usedBackend)
	}
	why := ""
	if !tokOK {
		why = strings.Join(reasons, ",")
	}
	if !tokOK {
		// R493-12c: НЕ молча. Раньше здесь был просто `return 0, "", false`, и
		// оператор не знал, что решение о росте окна посчитано по оценке ×1.98.
		if softLogAllowedR488(meta.ModelName, "exact_tokens_fallback", time.Now(),
			exactTokensFallbackWarnEveryR493) {
			logger.Get().Warnw("exact prompt tokens unavailable — growth decision falls back to estimate",
				"model", meta.ModelName, "reason", why,
				"candidates", strings.Join(candidates, ","),
				"timeout_ms", exactTokensTimeoutR473.Milliseconds(),
				"retry_timeout_ms", exactTokensRetryTimeoutR473.Milliseconds(),
				"impact", "оценка завышает ~в 2 раза (1.917…2.010 по 40 измерениям): "+
					"возможна лишняя перезагрузка модели под большее окно",
				// R812: подсказка называет, КАК читать reasons, — иначе оператор
				// снова видит «не удалось» и не знает, чинить ли токенизатор.
				"how_to_read_reasons", "model_not_loaded = узел ещё не загрузил модель "+
					"(норма при холодном старте и переезде сессии; следующий запрос посчитает точно); "+
					"no_tokenizer = модель загружена, но llama_tokenize не дал числа (это уже токенизатор); "+
					"timeout = узел не ответил за отведённое время",
				"hint", "увеличьте LB_PREFLIGHT_EXACT_TOKENS_TIMEOUT_MS или проверьте /api/tokenize воркера")
		}
		return 0, "", false
	}
	_ = why
	total, ok = n+exactTokensOverheadTokensR473, true
	exactTokensCachePutR473(key, total)
	return total, "tokenizer", true
}

// --- R812: выбор узла-токенизатора ------------------------------------------

// tokenizerHostCacheR812 — какой бэкенд последним ДАЛ точное число.
//
// ЗАЧЕМ. Токенизатор есть только у узла с загруженной моделью. Кандидатов может
// быть несколько (копии модели на разных узлах), и пробовать всех на каждом
// запросе — лишние HTTP-вызовы. Кэш помнит проверенный узел 60 секунд; при
// неудаче (source != tokenizer) запись снимается и идёт перебор.
var (
	tokenizerHostMuR812   sync.Mutex
	tokenizerHostDataR812 = map[string]tokenizerHostEntryR812{}
	tokenizerHostTTLR812  = time.Minute
)

type tokenizerHostEntryR812 struct {
	backendID string
	at        time.Time
}

func tokenizerHostCacheGetR812(model string) string {
	tokenizerHostMuR812.Lock()
	defer tokenizerHostMuR812.Unlock()
	e, ok := tokenizerHostDataR812[model]
	if !ok || time.Since(e.at) > tokenizerHostTTLR812 {
		return ""
	}
	return e.backendID
}

func tokenizerHostCachePutR812(model, backendID string) {
	if model == "" || backendID == "" {
		return
	}
	tokenizerHostMuR812.Lock()
	defer tokenizerHostMuR812.Unlock()
	if len(tokenizerHostDataR812) > 128 {
		for k := range tokenizerHostDataR812 {
			delete(tokenizerHostDataR812, k)
		}
	}
	tokenizerHostDataR812[model] = tokenizerHostEntryR812{backendID: backendID, at: time.Now()}
}

func tokenizerHostCacheDropR812(model string) {
	tokenizerHostMuR812.Lock()
	defer tokenizerHostMuR812.Unlock()
	delete(tokenizerHostDataR812, model)
}

// tokenizeCandidatesR812 — узлы, которые МОГУТ посчитать токены этой модели.
//
// Порядок: проверенный кэшем узел, затем узлы с ненулевым кэшированным окном
// (по убыванию), затем остальные llama_cpp-бэкенды — поллер может отставать на
// один тик, и именно этот случай давал «no_tokenizer» на исправном воркере.
func (p *Proxy) tokenizeCandidatesR812(model string) []string {
	if p == nil || model == "" {
		return nil
	}
	p.mu.RLock()
	ids := make([]string, 0, len(p.backends))
	for id, st := range p.backends {
		// Только текстовые узлы: у image/media-воркеров нет /api/tokenize
		// для этой модели, и попытка стоила бы таймаута на каждом запросе.
		if st == nil || st.Backend == nil || st.Backend.Type != types.BackendTypeLlamaCpp {
			continue
		}
		// R812-2: НЕ здоровый узел в горячем пути не спрашиваем.
		//
		// ЖИВОЙ ЗАМЕР на локальном стенде (30 ноября, 14:09:46): в состоянии
		// балансера остался бэкенд `cppworker-cyborg-bundled-agent` со
		// status=unhealthy, и перебор кандидатов стоил на нём 1.5 с + 6 с повтора
		// (`cppworker-cyborg-bundled-agent:timeout`) — то есть мёртвый узел
		// добавлял 7.5 с к запросу, который в это время искал токенизатор. Узел,
		// не прошедший health, не может быть источником факта: отказ от него —
		// честная оценка, а таймаут — просто задержка для клиента.
		if st.Backend.Status == types.StatusOffline || st.Backend.Status == types.StatusUnhealthy {
			continue
		}
		ids = append(ids, id)
	}
	p.mu.RUnlock()
	sort.Slice(ids, func(i, j int) bool {
		return p.loadedPerSeqNCtx(ids[i], model) > p.loadedPerSeqNCtx(ids[j], model)
	})
	out := make([]string, 0, len(ids))
	if cached := tokenizerHostCacheGetR812(model); cached != "" {
		for _, id := range ids {
			if id == cached {
				out = append(out, id)
				break
			}
		}
	}
	for _, id := range ids {
		if id == tokenizerHostCacheGetR812(model) {
			continue
		}
		out = append(out, id)
	}
	// Не больше четырёх: каждый вызов — до 1.5 с (+6 с повтор при таймауте);
	// больше — это уже диагностический перебор, а не быстрый путь.
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

// tokenizeAcrossCandidatesR812 — перебрать кандидатов до первого точного числа.
//
// Возвращает (токены, успех, узел, причины отказов). Причины — в порядке
// перебора, чтобы предупреждение объясняло ЧЕМ именно не подошёл каждый узел:
// "model_not_loaded" (воркер без модели — кэш балансера опередил реальность) или
// "no_tokenizer" (модель загружена, но llama_tokenize не дал числа).
func (p *Proxy) tokenizeAcrossCandidatesR812(candidates []string, model, sample string) (int, bool, string, []string) {
	return runTokenizeCandidatesR812(candidates,
		func(id string) string { return p.backendHTTPAddrByID(id) },
		func(addr string) (int, bool, string, bool) {
			return p.exactTokenizeDetailR812(addr, model, sample)
		})
}

// runTokenizeCandidatesR812 — чистый перебор (без Proxy): вынесен, чтобы правило
// «первый узел с точным числом побеждает; причины отказов остаются в журнале»
// проверялось тестом, а не только на живом стенде.
func runTokenizeCandidatesR812(
	candidates []string,
	resolve func(string) string,
	attempt func(string) (int, bool, string, bool),
) (int, bool, string, []string) {
	reasons := make([]string, 0, len(candidates))
	for _, id := range candidates {
		addr := resolve(id)
		if addr == "" {
			reasons = append(reasons, id+":no_addr")
			continue
		}
		n, ok, why, modelLoaded := attempt(addr)
		if ok {
			return n, true, id, reasons
		}
		if !modelLoaded && why == "no_tokenizer" {
			// Узел без модели — это не «токенизатор сломан», а неверный выбор узла.
			why = "model_not_loaded"
		}
		reasons = append(reasons, id+":"+why)
	}
	return 0, false, "", reasons
}

// exactTokenizeDetailR812 — как exactTokenizeWithRetryR493, но с признаком
// «воркер реально держит модель».
func (p *Proxy) exactTokenizeDetailR812(baseURL, model, text string) (int, bool, string, bool) {
	n, ok, why, loaded := p.callTokenizeDetailR812(baseURL, model, text, exactTokensTimeoutR473)
	if ok {
		return n, true, "", loaded
	}
	if why != "timeout" {
		return 0, false, why, loaded
	}
	n, ok, why, loaded = p.callTokenizeDetailR812(baseURL, model, text, exactTokensRetryTimeoutR473)
	return n, ok, why, loaded
}

// exactTokensJoinOrStartR473 — встать в уже идущий подсчёт или начать свой.
//
// shared=true означает «результат дал другой участник»: вызывающий сразу
// возвращает его и не делает HTTP.
func exactTokensJoinOrStartR473(key string) (tokens int, ok bool, shared bool) {
	exactTokensCacheMu.Lock()
	if inf, running := exactTokensInflightR473[key]; running {
		exactTokensCacheMu.Unlock()
		<-inf.done
		return inf.tokens, inf.ok, true
	}
	exactTokensInflightR473[key] = &exactInflightR473{done: make(chan struct{})}
	exactTokensCacheMu.Unlock()
	return 0, false, false
}

// exactTokensPublishR473 — отдать результат ожидающим и снять пометку «идёт».
func exactTokensPublishR473(key string, tokens *int, ok *bool) {
	exactTokensCacheMu.Lock()
	inf, running := exactTokensInflightR473[key]
	if running {
		inf.tokens, inf.ok = *tokens, *ok
		delete(exactTokensInflightR473, key)
		close(inf.done)
	}
	exactTokensCacheMu.Unlock()
}

// callTokenizeR473 — HTTP-вызов /api/tokenize. Отдельная функция, чтобы её можно
// было проверить тестом без Proxy и без живого воркера.
// exactTokenizeWithRetryR493 — подсчёт с ОДНИМ повтором при таймауте.
//
// Повод: таймаут первого вызова в 1.5 с — обычное дело на большом промпте
// (сотни КБ) и загруженном воркере. Раньше это молча давало оценку ×1.98 и могло
// стоить перезагрузки 27B (R83: 62/64 слоёв, stage=degraded).
func (p *Proxy) exactTokenizeWithRetryR493(baseURL, model, text string) (int, bool, string) {
	n, ok, why := p.callTokenizeTimeoutR493(baseURL, model, text, exactTokensTimeoutR473)
	if ok {
		return n, true, ""
	}
	if why != "timeout" {
		return 0, false, why
	}
	n, ok, why2 := p.callTokenizeTimeoutR493(baseURL, model, text, exactTokensRetryTimeoutR473)
	if ok {
		return n, true, ""
	}
	return 0, false, "timeout_after_retry:" + why2
}

func (p *Proxy) callTokenizeR473(baseURL, model, text string) (int, bool) {
	n, ok, _ := p.callTokenizeTimeoutR493(baseURL, model, text, exactTokensTimeoutR473)
	return n, ok
}

// callTokenizeTimeoutR493 — один вызов /api/tokenize с причиной отказа:
// "" (успех), "marshal", "request", "timeout", "status_<код>", "decode",
// "no_tokenizer" (воркер вернул source != tokenizer).
func (p *Proxy) callTokenizeTimeoutR493(baseURL, model, text string, timeout time.Duration) (int, bool, string) {
	n, ok, why, _ := p.callTokenizeDetailR812(baseURL, model, text, timeout)
	return n, ok, why
}

// callTokenizeDetailR812 — вызов /api/tokenize с признаком model_loaded.
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. Ответ «source != tokenizer» имеет две РАЗНЫЕ причины:
// (а) узел не держит модель (кэш балансера опередил воркер) — нужно пробовать
// другой узел; (б) модель загружена, но llama_tokenize не дал числа — другой узел
// не поможет. Раньше обе склеивались в «no_tokenizer», и диагноз упирался в
// «токенизатор сломан». Воркер отдаёт model_loaded — используем его.
func (p *Proxy) callTokenizeDetailR812(baseURL, model, text string, timeout time.Duration) (int, bool, string, bool) {
	body, err := json.Marshal(map[string]string{"model": model, "text": text})
	if err != nil {
		return 0, false, "marshal", false
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/tokenize",
		bytes.NewReader(body))
	if err != nil {
		return 0, false, "request", false
	}
	req.Header.Set("Content-Type", "application/json")
	// Тот же токен, что балансер использует для остальных ручек воркера:
	// /api/tokenize закрыт authMiddleware.
	for _, key := range []string{"CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if tok := strings.TrimSpace(os.Getenv(key)); tok != "" {
			req.Header.Set("X-API-Token", tok)
			break
		}
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		if os.IsTimeout(err) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
			return 0, false, "timeout", false
		}
		return 0, false, "request", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false, "status_" + strconv.Itoa(resp.StatusCode), false
	}
	var out tokenizeResponseR473
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, false, "decode", false
	}
	if out.Source != "tokenizer" || out.Tokens <= 0 {
		return 0, false, "no_tokenizer", out.ModelLoaded
	}
	return out.Tokens, true, "", out.ModelLoaded
}

// exactSampleWithToolsR473 — образец для точного подсчёта: текст сообщений плюс
// сериализованные tools[].
//
// ПОЧЕМУ С TOOLS. Схемы инструментов реально занимают место в промпте: у Cline
// их 6, у DSH — 35 (это ~12k токенов на ровном месте). Эвристика оценивала
// только текст сообщений, поэтому на агентских запросах систематически занижала
// долю tools, а калибровка потом «лечила» это общим коэффициентом. Точный
// подсчёт должен видеть то же, что увидит шаблон, иначе смысла в нём нет.
func exactSampleWithToolsR473(text string, tools any) string {
	if tools == nil {
		return text
	}
	encoded, err := json.Marshal(tools)
	if err != nil || len(encoded) == 0 || string(encoded) == "null" || string(encoded) == "[]" {
		return text
	}
	if text == "" {
		return string(encoded)
	}
	return text + "\n" + string(encoded)
}

// applyExactPromptTokensR473 — заменить калиброванную оценку точным числом, если
// оно есть. Вызывается из applyPromptCalibration — единственной точки, через
// которую решения (preflight, growth guard, reload) читают метаданные запроса.
//
// Калибровку при этом НЕ обучаем (promptCalib.note уже сделан по эвристике):
// иначе точное число и коэффициент начнут подгонять друг друга.
func (p *Proxy) applyExactPromptTokensR473(meta *RequestMeta) {
	exact, source, ok := p.exactPromptTokensR473(meta)
	if !ok {
		return
	}
	estimated := meta.EstimatedPromptTokens
	meta.EstimatedPromptTokens = exact
	meta.PromptTokensSource = "tokenizer"
	if source != "tokenizer" {
		// Не наш подсчёт: второй путь того же запроса (cache) или параллельный
		// участник (shared). Info на каждый — это два одинаковых числа в логе.
		logger.Get().Debugw("prompt tokens: число получено без нового вызова токенизатора (R473)",
			"model", meta.ModelName, "source", source,
			"estimated_tokens", estimated, "exact_tokens", exact)
		return
	}
	logger.Get().Infow("prompt tokens: точный подсчёт токенизатором (R473)",
		"request_id", meta.RequestID,
		"model", meta.ModelName,
		"estimated_tokens", estimated,
		"exact_tokens", exact,
		"sample_bytes", len(meta.ExactSampleText),
		"note", "оценка заменена фактом: решения об окне считаются по реальному числу")
}
