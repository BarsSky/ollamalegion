// Package hfpull — загрузка весов с HuggingFace Hub для воркеров, которым
// нельзя линковаться с torch, CUDA и cgo.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ПАКЕТ. Логика HF-загрузки уже существует дважды:
// internal/cppbackend (hf_downloader*.go, hf_bundle.go — ею живёт sdworker) и
// internal/trainrun/hf_datasets.go (датасеты тренера). Оба места достать из
// медиа-воркера нельзя: cppbackend импортирует c/bridge, то есть тянет cgo и
// llama.cpp в образ, которому нужен только HTTP-клиент. Поэтому здесь
// минимальный самодостаточный слой на stdlib: поиск, список файлов (с LFS
// sha256), выбор файлов по шаблонам, докачиваемая загрузка и манифест
// установки. Ни движка, ни каталога моделей пакет не знает — это делает
// вызывающий.
//
// ЧТО ЗДЕСЬ ПРИНЦИПИАЛЬНО ЖЁСТКО:
//
//   - путь файла из ответа API не может выйти за корень установки (path safety);
//   - размер и sha256 проверяются ДО переименования .part в целевой файл;
//   - установка считается состоявшейся только после записи манифеста: набор
//     файлов, скачанный наполовину, не должен выглядеть как «модель на месте»;
//   - ошибки типизированы (gated/404/429/…): воркер отдаёт клиенту не «500», а
//     действие, которое нужно сделать оператору.
//
// ЧЕГО ЗДЕСЬ НЕТ И НЕ БУДЕТ. Аутентификации, очередей и прогресса заданий — это
// genapi/genjob. Пакет знает только «есть ли файлы на диске» и «скачай их».
package hfpull

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// DefaultEndpoint — адрес хаба. Переопределяется HF_ENDPOINT (зеркало):
// у установок без прямого доступа к huggingface.co это единственный способ
// скачать веса, а зашитый хост сделал бы такой стенд неработоспособным.
const DefaultEndpoint = "https://huggingface.co"

// DefaultRevision — ветка по умолчанию. Пустая ревизия в API означает то же
// самое, но в манифесте нужен конкретный литерал: иначе «main» однажды
// окажется другой и установка молча разойдётся с диском.
const DefaultRevision = "main"

// Config — параметры клиента. Значения по умолчанию годятся для публичного
// хаба: адрес DefaultEndpoint, без токена, http.Client с таймаутом на запрос.
type Config struct {
	// Endpoint — базовый URL без хвостового слэша. Пусто — DefaultEndpoint.
	Endpoint string
	// Token — read-токен HF. Нужен для gated/private репозиториев; для
	// публичных не обязателен.
	Token string
	// HTTPClient — клиент для запросов. nil — клиент по умолчанию.
	HTTPClient *http.Client
	// UserAgent — представление клиента хабу. Пусто — "ollama-loadbalancer".
	UserAgent string
	// Now — источник времени (тесты). nil — time.Now.
	Now func() time.Time
}

// Client — доступ к Hub API и к файлам. Потокобезопасен: токен и адрес
// меняются только до начала работы.
type Client struct {
	endpoint  string
	token     string
	http      *http.Client
	userAgent string
	now       func() time.Time
}

// NewClient собирает клиент. Ошибок не возвращает: неверный адрес выяснится
// на первом запросе с типизированной ошибкой, а падать на старте воркера из-за
// опечатки в HF_ENDPOINT незачем — воркер умеет работать и без сети.
func NewClient(cfg Config) *Client {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	endpoint = strings.TrimRight(endpoint, "/")
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Minute}
	}
	ua := cfg.UserAgent
	if ua == "" {
		ua = "ollama-loadbalancer"
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Client{endpoint: endpoint, token: strings.TrimSpace(cfg.Token), http: hc, userAgent: ua, now: now}
}

// NewClientFromEnv — клиент с адресом и токеном из окружения (HF_ENDPOINT,
// HF_TOKEN). Токен в конфиге каталога не хранится: это секрет, и в каталоге
// ему место только как имя переменной.
func NewClientFromEnv(hc *http.Client) *Client {
	return NewClient(Config{
		Endpoint:   os.Getenv("HF_ENDPOINT"),
		Token:      os.Getenv("HF_TOKEN"),
		HTTPClient: hc,
	})
}

// Endpoint — фактический адрес хаба (без хвостового слэша).
func (c *Client) Endpoint() string { return c.endpoint }

// HasToken — задан ли токен. Нужен для подсказки «почему gated-репозиторий
// отвечает 401», а не для логики.
func (c *Client) HasToken() bool { return c.token != "" }

// Kind — класс ошибки. Клиент воркера превращает его в HTTP-код и в
// человеческую подсказку; тексты ошибок для оператора живут здесь же.
type Kind string

const (
	// KindUsage — ошибка во входных данных (пустой repo, кривой шаблон файла).
	KindUsage Kind = "usage"
	// KindNotFound — репозитория/ревизии/файла нет.
	KindNotFound Kind = "not_found"
	// KindGated — репозиторий требует принятия лицензии или токена.
	KindGated Kind = "gated"
	// KindAuth — токен есть, но не принят (протух, нет прав).
	KindAuth Kind = "auth"
	// KindRateLimited — хаб ограничил частоту запросов.
	KindRateLimited Kind = "rate_limited"
	// KindNetwork — сеть/таймаут/DNS: повторяемая ошибка.
	KindNetwork Kind = "network"
	// KindServer — 5xx хаба или прокси.
	KindServer Kind = "server"
	// KindIntegrity — размер или sha256 не совпали с ожидаемым.
	KindIntegrity Kind = "integrity"
	// KindLimit — файл/набор больше разрешённого лимита.
	KindLimit Kind = "limit"
	// KindPath — путь из API небезопасен (выход за корень, абсолютный).
	KindPath Kind = "path"
	// KindCanceled — загрузка отменена контекстом.
	KindCanceled Kind = "canceled"
)

// Error — типизированная ошибка загрузки. Поля Repo/Path/Status заполняются
// там, где они известны: по ним UI показывает, ЧТО именно не скачалось, а не
// общий текст «ошибка сети».
type Error struct {
	Kind    Kind
	Op      string
	Repo    string
	Path    string
	Status  int
	Message string
	Hint    string
	Err     error
}

func (e *Error) Error() string {
	loc := e.Repo
	if loc != "" && e.Path != "" {
		loc += "/" + e.Path
	}
	var b strings.Builder
	if e.Op != "" {
		b.WriteString(e.Op)
		if loc != "" {
			b.WriteString(" " + loc)
		}
		b.WriteString(": ")
	} else if loc != "" {
		b.WriteString(loc + ": ")
	}
	msg := e.Message
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	b.WriteString(msg)
	if e.Hint != "" {
		b.WriteString(" (" + e.Hint + ")")
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.Err }

// Is — сравнение по классу: errors.Is(err, ...) проверяет Kind, не текст.
func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Kind == "" || t.Kind == e.Kind
}

// KindOf — класс ошибки (пусто для не-типизированной).
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// HintOf — подсказка из типизированной ошибки (пусто, если её нет).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ, А НЕ МЕТОД: поле Hint уже занято, и переименовывать
// его в HintText ради интерфейса значило бы менять форму JSON-ответов ради
// удобства одной строки кода.
func HintOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Hint
	}
	return ""
}

// HTTPStatus — какой код отдать клиенту воркера. Отдельно от Kind, потому что
// «нет файла на хабе» и «нет прав» — разные коды, а «лимит» на сервере — 413.
func HTTPStatus(err error) int {
	var e *Error
	if !errors.As(err, &e) {
		return http.StatusInternalServerError
	}
	switch e.Kind {
	case KindUsage, KindPath:
		return http.StatusBadRequest
	case KindNotFound:
		return http.StatusNotFound
	case KindGated, KindAuth:
		return http.StatusForbidden
	case KindRateLimited:
		return http.StatusTooManyRequests
	case KindLimit:
		return http.StatusRequestEntityTooLarge
	case KindCanceled:
		return http.StatusRequestTimeout
	case KindNetwork, KindServer:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

// HintFor — подсказка оператору по классу ошибки. Одна на класс: экран
// «Источники моделей» показывает её рядом с ошибкой, и она не должна
// расходиться между вызовами (иначе оператор получает три разных совета на
// одну и ту же причину).
func HintFor(k Kind) string {
	switch k {
	case KindGated:
		return "примите лицензию на странице репозитория и задайте HF_TOKEN в окружении воркера"
	case KindAuth:
		return "проверьте HF_TOKEN: хаб не принял токен"
	case KindRateLimited:
		return "хаб ограничил частоту: повторите через несколько минут или задайте HF_TOKEN"
	case KindNetwork:
		return "проверьте сеть/DNS воркера или задайте HF_ENDPOINT зеркала"
	case KindIntegrity:
		return "файл скачался повреждённым: повторите загрузку"
	case KindLimit:
		return "поднимите лимит (MEDIA_HF_MAX_FILE_MB / MEDIA_HF_MAX_TOTAL_MB) или выберите файлы явно"
	case KindNotFound:
		return "проверьте имя репозитория и ревизию"
	case KindPath:
		return "ответ хаба содержит небезопасный путь — не устанавливайте этот репозиторий"
	}
	return ""
}

// newError собирает ошибку с подсказкой по классу.
func newError(kind Kind, op, repo, path string, cause error) *Error {
	return &Error{Kind: kind, Op: op, Repo: repo, Path: path, Err: cause, Hint: HintFor(kind)}
}

// apiURL собирает адрес API-метода: {endpoint}{path}.
func (c *Client) apiURL(path string) string { return c.endpoint + path }

// resolveURL — адрес файла в репозитории. Именно этот URL отдаёт содержимое:
// хаб отвечает 302 на CDN, а net/http по умолчанию Authorization на чужой
// домен НЕ переносит (иначе токен утёк бы в CDN-лог).
func (c *Client) resolveURL(repo, revision, path string) string {
	return fmt.Sprintf("%s/%s/resolve/%s/%s",
		c.endpoint,
		escapeRepo(repo),
		url.PathEscape(escapeRevision(revision)),
		escapePath(path))
}

// repoURL — страница репозитория (для подсказки «примите лицензию»).
func (c *Client) repoURL(repo string) string { return c.endpoint + "/" + escapeRepo(repo) }

// escapeRepo — "org/name" в вид для пути URL. Сегменты кодируются отдельно,
// чтобы "/" остался разделителем.
func escapeRepo(repo string) string {
	parts := strings.Split(repo, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// escapeRevision — ревизия это один сегмент пути (ветка/тег/коммит), поэтому
// "/" в ней кодируется.
func escapeRevision(rev string) string { return strings.ReplaceAll(rev, "/", "%2F") }

// escapePath — путь файла внутри репозитория кодируется посегментно.
func escapePath(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// do выполняет запрос с авторизацией и превращает HTTP-ответ в типизированную
// ошибку. body читает вызывающий (для дерева/поиска) либо потоково (файл).
func (c *Client) do(ctx context.Context, op, repo, path, urlStr string, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, newError(KindUsage, op, repo, path, err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, &Error{Kind: KindCanceled, Op: op, Repo: repo, Path: path, Err: ctxErr, Hint: "загрузка отменена"}
		}
		return nil, newError(KindNetwork, op, repo, path, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	// Тело ошибки хаба — короткий JSON {"error": "..."}; он полезнее кода
	// статуса, поэтому читаем с потолком, чтобы кривой прокси не отдал нам
	// гигабайт HTML.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	return nil, c.statusError(op, repo, path, resp.StatusCode, body)
}

// statusError переводит код ответа хаба в класс ошибки и текст для оператора.
func (c *Client) statusError(op, repo, path string, status int, body []byte) *Error {
	detail := hubDetail(body)
	e := &Error{Op: op, Repo: repo, Path: path, Status: status, Hint: ""}
	switch {
	case status == http.StatusNotFound:
		e.Kind = KindNotFound
		e.Message = "не найдено на хабе"
		e.Hint = HintFor(KindNotFound)
	case status == http.StatusUnauthorized:
		// 401 на публичном хабе означает именно «нужен токен»; на gated —
		// «токен есть, но лицензия не принята». Различить их по коду нельзя,
		// различаем по наличию токена: без токена совет «примите лицензию»
		// бесполезен, с токеном — наоборот.
		if c.token == "" {
			e.Kind = KindGated
			e.Message = "репозиторий закрыт: нужен токен HuggingFace"
			e.Hint = HintFor(KindGated) + ": " + c.repoURL(repo)
		} else {
			e.Kind = KindAuth
			e.Message = "хаб не принял токен"
			e.Hint = HintFor(KindAuth)
		}
	case status == http.StatusForbidden:
		e.Kind = KindGated
		e.Message = "доступ к репозиторию закрыт (gated/private)"
		e.Hint = HintFor(KindGated) + ": " + c.repoURL(repo)
	case status == http.StatusTooManyRequests:
		e.Kind = KindRateLimited
		e.Message = "хаб ограничил частоту запросов"
		e.Hint = HintFor(KindRateLimited)
	case status == http.StatusGone || status == http.StatusUnavailableForLegalReasons:
		e.Kind = KindNotFound
		e.Message = "репозиторий снят с хаба"
		e.Hint = HintFor(KindNotFound)
	case status >= 500:
		e.Kind = KindServer
		e.Message = fmt.Sprintf("хаб ответил %d", status)
		e.Hint = HintFor(KindNetwork)
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		e.Kind = KindNetwork
		e.Message = "таймаут ответа хаба"
		e.Hint = HintFor(KindNetwork)
	default:
		e.Kind = KindServer
		e.Message = fmt.Sprintf("неожиданный ответ хаба %d", status)
	}
	// Деталь хаба дописывается к ЛЮБОМУ классу: она объясняет причину
	// («gated repo, await a review», «rate limit exceeded»), а класс задаёт
	// действие. Без неё оператор видит «ограничил частоту» без намёка на
	// источник ограничения.
	if detail != "" {
		e.Message += ": " + detail
	}
	return e
}

// hubDetail вытаскивает человекочитаемую часть из тела ошибки хаба.
func hubDetail(body []byte) string {
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		if s := strings.TrimSpace(payload.Error); s != "" {
			return s
		}
		if s := strings.TrimSpace(payload.Message); s != "" {
			return s
		}
	}
	s := strings.TrimSpace(string(body))
	// HTML-страницу прокси в текст ошибки не тащим: она не про наш запрос.
	if strings.HasPrefix(s, "<") {
		return ""
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
