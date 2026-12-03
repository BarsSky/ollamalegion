package hfpull

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// RepoInfo — репозиторий в результатах поиска. Поля повторяют то, что реально
// отдаёт /api/models (id/author/downloads/pipeline_tag), а не «удобную модель»:
// экран источников показывает ровно эти числа, и подмена имени поля здесь
// стоила бы дефекта «поиск нашёл, а страница пустая».
type RepoInfo struct {
	ID           string   `json:"id"`
	Author       string   `json:"author,omitempty"`
	Name         string   `json:"name,omitempty"`
	Downloads    int      `json:"downloads"`
	Likes        int      `json:"likes"`
	PipelineTag  string   `json:"pipelineTag,omitempty"`
	Library      string   `json:"library,omitempty"`
	LastModified string   `json:"lastModified,omitempty"`
	Gated        bool     `json:"gated"`
	Private      bool     `json:"private"`
	Tags         []string `json:"tags,omitempty"`
}

// FileInfo — файл в репозитории.
//
// SHA256 заполняется только для LFS-файлов: обычный файл хаб адресует git-blob
// sha1, а не sha256, и «проверка sha256» по нему была бы проверкой другого
// хеша. Пустой SHA256 означает «сверяем только размер» — это честнее, чем
// обещать контрольную сумму, которой у нас нет.
type FileInfo struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	LFS    bool   `json:"lfs,omitempty"`
}

// modelSearchItem — элемент ответа /api/models (поиск).
type modelSearchItem struct {
	ID          string   `json:"id"`
	ModelID     string   `json:"modelId"`
	Author      string   `json:"author"`
	Downloads   int      `json:"downloads"`
	Likes       int      `json:"likes"`
	PipelineTag string   `json:"pipeline_tag"`
	Library     string   `json:"library_name"`
	CreatedAt   string   `json:"createdAt"`
	LastMod     string   `json:"lastModified"`
	Gated       any      `json:"gated"`
	Private     bool     `json:"private"`
	Tags        []string `json:"tags"`
}

// gatedFlag разбирает поле gated: хаб отдаёт то bool, то строку
// ("manual"/"auto"). Ошибка разбора здесь не нужна: gated влияет только на
// подсказку, а не на выбор файлов.
func gatedFlag(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != "" && x != "false"
	default:
		return false
	}
}

// Search ищет репозитории по строке. Пустой запрос — ошибка: «показать все
// модели хаба» это не поиск, а выкачивание десятков тысяч строк.
func (c *Client) Search(ctx context.Context, query string, limit int) ([]RepoInfo, error) {
	op := "поиск репозиториев"
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, &Error{Kind: KindUsage, Op: op, Message: "пустой запрос поиска", Hint: "укажите подстроку имени репозитория"}
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	q := url.Values{}
	q.Set("search", query)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("sort", "downloads")
	q.Set("direction", "-1")
	q.Set("full", "true")

	resp, err := c.do(ctx, op, "", "", c.apiURL("/api/models?"+q.Encode()), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var items []modelSearchItem
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&items); err != nil {
		return nil, newError(KindNetwork, op, "", "", fmt.Errorf("разбор ответа поиска: %w", err))
	}
	out := make([]RepoInfo, 0, len(items))
	for _, it := range items {
		id := it.ID
		if id == "" {
			id = it.ModelID
		}
		if id == "" {
			continue
		}
		info := RepoInfo{
			ID:           id,
			Author:       it.Author,
			Downloads:    it.Downloads,
			Likes:        it.Likes,
			PipelineTag:  it.PipelineTag,
			Library:      it.Library,
			LastModified: it.LastMod,
			Gated:        gatedFlag(it.Gated),
			Private:      it.Private,
			Tags:         it.Tags,
		}
		if info.LastModified == "" {
			info.LastModified = it.CreatedAt
		}
		if owner, name, ok := strings.Cut(id, "/"); ok {
			info.Author = owner
			info.Name = name
		}
		out = append(out, info)
	}
	return out, nil
}

// Info — карточка репозитория: /api/models/{repo} отдаёт gated/private явно,
// тогда как поиск их не сообщает. Нужна до загрузки: gated-репозиторий лучше
// объяснить сразу, чем упасть на 401 посреди скачивания 10 ГБ.
func (c *Client) Info(ctx context.Context, repo string) (RepoInfo, error) {
	op := "карточка репозитория"
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return RepoInfo{}, &Error{Kind: KindUsage, Op: op, Message: "не задан репозиторий", Hint: "укажите owner/name"}
	}
	resp, err := c.do(ctx, op, repo, "", c.apiURL("/api/models/"+escapeRepo(repo)), nil)
	if err != nil {
		return RepoInfo{}, err
	}
	defer resp.Body.Close()
	var it modelSearchItem
	if err := json.NewDecoder(resp.Body).Decode(&it); err != nil {
		return RepoInfo{}, newError(KindNetwork, op, repo, "", fmt.Errorf("разбор карточки: %w", err))
	}
	id := it.ID
	if id == "" {
		id = repo
	}
	info := RepoInfo{
		ID:           id,
		Author:       it.Author,
		Downloads:    it.Downloads,
		Likes:        it.Likes,
		PipelineTag:  it.PipelineTag,
		Library:      it.Library,
		LastModified: it.LastMod,
		Gated:        gatedFlag(it.Gated),
		Private:      it.Private,
		Tags:         it.Tags,
	}
	if owner, name, ok := strings.Cut(id, "/"); ok {
		info.Author = owner
		info.Name = name
	}
	return info, nil
}

// treeEntry — элемент ответа /api/models/{repo}/tree/{rev}?expand=true.
type treeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		OID  string `json:"oid"`
		Size int64  `json:"size"`
	} `json:"lfs"`
}

// maxTreePages — потолок страниц дерева. Одна страница = 100 записей; больше
// 100 страниц (10k файлов) для модели — это либо датасет, либо ошибка: молча
// читать такое дерево значит занять воркер на минуты без прогресса.
const maxTreePages = 100

// treePageLimit — размер страницы дерева. ИМЕННО 100, А НЕ 1000: на `limit=1000`
// хаб отвечает 400 «Invalid limit for index tree pagination» (проверено живым
// запросом 2026-12-04 — список файлов не работал вовсе, а тесты на httptest
// этого не видели, потому что мок любой limit принимает).
const treePageLimit = 100

// Files возвращает файлы репозитория (рекурсивно), с размерами и LFS sha256.
// Каталоги и символические ссылки не возвращаются: каталог — не файл, а
// symlink без разрешения цели скопировался бы битым.
func (c *Client) Files(ctx context.Context, repo, revision string) ([]FileInfo, error) {
	op := "список файлов"
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, &Error{Kind: KindUsage, Op: op, Message: "не задан репозиторий"}
	}
	revision = strings.TrimSpace(revision)
	if revision == "" {
		revision = DefaultRevision
	}

	next := fmt.Sprintf("%s/api/models/%s/tree/%s?recursive=true&expand=true&limit=%d",
		c.endpoint, escapeRepo(repo), url.PathEscape(revision), treePageLimit)

	var out []FileInfo
	for page := 0; next != "" && page < maxTreePages; page++ {
		resp, err := c.do(ctx, op, repo, "", next, nil)
		if err != nil {
			return nil, err
		}
		var entries []treeEntry
		decErr := json.NewDecoder(resp.Body).Decode(&entries)
		link := resp.Header.Get("Link")
		resp.Body.Close()
		if decErr != nil {
			return nil, newError(KindNetwork, op, repo, "", fmt.Errorf("разбор дерева репозитория: %w", decErr))
		}
		for _, e := range entries {
			if e.Type != "" && e.Type != "file" {
				continue
			}
			info := FileInfo{Path: e.Path, Size: e.Size}
			if e.LFS != nil {
				info.LFS = true
				info.SHA256 = strings.TrimPrefix(strings.TrimSpace(e.LFS.OID), "sha256:")
				if e.LFS.Size > 0 {
					info.Size = e.LFS.Size
				}
			}
			out = append(out, info)
		}
		next = nextPageURL(next, link)
	}
	if len(out) == 0 {
		return nil, &Error{Kind: KindNotFound, Op: op, Repo: repo,
			Message: "в репозитории нет файлов", Hint: HintFor(KindNotFound)}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// nextPageURL вытаскивает адрес следующей страницы из заголовка Link.
// Формат: <https://…?cursor=…>; rel="next".
func nextPageURL(current, link string) string {
	if link == "" {
		return ""
	}
	for _, part := range strings.Split(link, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start := strings.Index(part, "<")
		end := strings.Index(part, ">")
		if start < 0 || end <= start {
			continue
		}
		target := part[start+1 : end]
		if strings.HasPrefix(target, "/") {
			// Относительная ссылка: склеиваем с адресом запроса по схеме и хосту.
			if u, err := url.Parse(current); err == nil {
				return u.Scheme + "://" + u.Host + target
			}
		}
		return target
	}
	return ""
}
