package hfpull

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Source — что именно скачать из хаба. Это ЯВНОЕ описание, а не «модель целиком»:
// у ACE-Step репозиторий 10 ГБ и половину его (README, .gitattributes, чужие
// подкаталоги) качать незачем, а у Hunyuan3D в одном репозитории лежат три
// варианта DiT и три VAE — оператору нужен один.
type Source struct {
	// Repo — owner/name на хабе.
	Repo string `json:"repo"`
	// Revision — ветка/тег/коммит. Пусто — main.
	Revision string `json:"revision,omitempty"`
	// Files — шаблоны путей. Пусто — весь репозиторий (без служебных файлов).
	//
	// ПРАВИЛА (и почему именно они):
	//   - литерал без метасимволов и без слэша на конце выбирает файл И каталог
	//     целиком: "vae" == "vae/**" (иначе пришлось бы писать звёздочки в
	//     каталоге руками);
	//   - шаблон с метасимволами и без "/" сверяется с ИМЕНЕМ файла на любой
	//     глубине: "*.safetensors" находит и vae/diffusion_pytorch_model.safetensors;
	//   - шаблон со слэшем сверяется с путём целиком, где "*" не переходит
	//     через "/", а "**" переходит: "hunyuan3d-dit-v2-mini-turbo/*".
	Files []string `json:"files,omitempty"`
	// Label — человекочитаемое имя для сообщений (например "ace-step-1.5/
	// acestep-v15-turbo"). На логику не влияет.
	Label string `json:"label,omitempty"`
}

// repoPattern — owner/name. Ровно два сегмента: официальные id моделей хаба
// всегда такие, а «просто имя» почти всегда опечатка, которую лучше поймать до
// запроса в сеть.
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// revisionPattern — один сегмент пути: буквы/цифры/._-. Ветка с "/" не
// поддержана осознанно: ревизия становится именем каталога установки, и
// "feature/x" молча превратился бы в два вложенных каталога, а два разных
// источника — в один.
var revisionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Normalized возвращает источник с дефолтной ревизией, нормализованными
// шаблонами и без дублей. Неверные данные — KindUsage: до сети дело не дойдёт.
func (s Source) Normalized() (Source, error) {
	out := Source{Repo: strings.TrimSpace(s.Repo), Label: strings.TrimSpace(s.Label)}
	if out.Repo == "" {
		return Source{}, &Error{Kind: KindUsage, Op: "источник", Message: "не задан репозиторий", Hint: "укажите owner/name на HuggingFace"}
	}
	if !repoPattern.MatchString(out.Repo) {
		return Source{}, &Error{Kind: KindUsage, Op: "источник", Repo: out.Repo,
			Message: "репозиторий должен быть в виде owner/name", Hint: "например ACE-Music/Ace-Step1.5"}
	}

	out.Revision = strings.TrimSpace(s.Revision)
	if out.Revision == "" {
		out.Revision = DefaultRevision
	}
	if !revisionPattern.MatchString(out.Revision) {
		return Source{}, &Error{Kind: KindUsage, Op: "источник", Repo: out.Repo,
			Message: fmt.Sprintf("ревизия %q не годится", out.Revision),
			Hint:    "ветка/тег/коммит из букв, цифр, точки, дефиса, подчёркивания"}
	}

	seen := map[string]bool{}
	for _, raw := range s.Files {
		p := normalizePattern(raw)
		if p == "" {
			continue
		}
		if err := validatePattern(out.Repo, p); err != nil {
			return Source{}, err
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out.Files = append(out.Files, p)
	}
	return out, nil
}

// Key — идентификатор источника для карт состояний: repo@revision.
func (s Source) Key() string {
	rev := s.Revision
	if rev == "" {
		rev = DefaultRevision
	}
	return s.Repo + "@" + rev
}

// String — для сообщений.
func (s Source) String() string {
	if s.Label != "" {
		return s.Label
	}
	return s.Key()
}

// normalizePattern приводит шаблон к каноническому виду.
func normalizePattern(raw string) string {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	p = strings.TrimSuffix(p, "/")
	return strings.TrimSpace(p)
}

// validatePattern запрещает абсолютные пути и выход за корень: шаблон попадает
// в файловую систему установки, и "../" в каталоге означал бы запись вне
// корня загрузок.
func validatePattern(repo, p string) error {
	if strings.HasPrefix(p, "/") || (len(p) > 1 && p[1] == ':') {
		return &Error{Kind: KindPath, Op: "источник", Repo: repo, Path: p,
			Message: "абсолютный путь в шаблоне файла недопустим", Hint: "укажите путь относительно корня репозитория"}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return &Error{Kind: KindPath, Op: "источник", Repo: repo, Path: p,
				Message: "шаблон выходит за корень репозитория", Hint: `сегмент ".." запрещён`}
		}
	}
	return nil
}

// hasMeta — есть ли в шаблоне метасимволы.
func hasMeta(p string) bool {
	return strings.ContainsAny(p, "*?[")
}

// MatchPath — подходит ли путь файла под шаблон источника. Экспортирована,
// чтобы каталог моделей и тесты пользовались ТОЙ ЖЕ функцией, что и загрузчик:
// две реализации сопоставления разошлись бы на первом же хитром шаблоне.
func MatchPath(pattern, filePath string) bool {
	pattern = normalizePattern(pattern)
	filePath = strings.TrimPrefix(strings.ReplaceAll(filePath, "\\", "/"), "./")
	if pattern == "" || filePath == "" {
		return false
	}
	// Метасимволы без слэша — по имени файла на любой глубине.
	if !strings.Contains(pattern, "/") {
		if !hasMeta(pattern) {
			return filePath == pattern || strings.HasPrefix(filePath, pattern+"/")
		}
		ok, err := path.Match(pattern, path.Base(filePath))
		return err == nil && ok
	}
	// Литерал со слэшем: точное совпадение файла или префикс каталога.
	if !hasMeta(pattern) {
		return filePath == pattern || strings.HasPrefix(filePath, pattern+"/")
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(filePath, "/"))
}

// matchSegments сопоставляет сегменты шаблона и пути; "**" переходит через
// любое число сегментов (включая ноль).
func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// "**" в конце совпадает с любым остатком пути.
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], segs[0])
		if err != nil || !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

// isMetaFile — служебные файлы git-репозитория. Они не нужны ни одному
// движку, а в манифесте установки выглядели бы как «не хватает файла», если
// оператор удалит их руками.
func isMetaFile(p string) bool {
	switch path.Base(p) {
	case ".gitattributes", ".gitignore", ".gitmodules", ".lfsconfig", ".git-blame-ignore-revs":
		return true
	}
	return false
}

// Resolve превращает источник в конкретный список файлов с размерами и
// sha256 — то есть в план загрузки. Сеть здесь обязательна: размеры и хеши
// знает только хаб.
//
// Почему ошибка на «шаблон не совпал ни с одним файлом»: молча пропустить его
// значило бы поставить модель без весов и показать «готово». Оператор увидел
// бы ошибку движка через десять минут вместо опечатки сразу.
func (c *Client) Resolve(ctx context.Context, src Source) ([]FileInfo, error) {
	op := "план загрузки"
	norm, err := src.Normalized()
	if err != nil {
		return nil, err
	}
	all, err := c.Files(ctx, norm.Repo, norm.Revision)
	if err != nil {
		return nil, err
	}

	available := make([]FileInfo, 0, len(all))
	for _, f := range all {
		if isMetaFile(f.Path) {
			continue
		}
		available = append(available, f)
	}
	if len(available) == 0 {
		return nil, &Error{Kind: KindNotFound, Op: op, Repo: norm.Repo, Message: "в репозитории только служебные файлы", Hint: HintFor(KindNotFound)}
	}

	// Пустой список шаблонов — весь репозиторий. Это осознанный режим: так
	// ставятся маленькие репозитории, где выбирать нечего.
	if len(norm.Files) == 0 {
		return available, nil
	}

	var out []FileInfo
	taken := map[string]bool{}
	var unmatched []string
	for _, pattern := range norm.Files {
		hit := 0
		for _, f := range available {
			if !MatchPath(pattern, f.Path) {
				continue
			}
			hit++
			if taken[f.Path] {
				continue
			}
			taken[f.Path] = true
			out = append(out, f)
		}
		if hit == 0 {
			unmatched = append(unmatched, pattern)
		}
	}
	if len(unmatched) > 0 {
		return nil, &Error{Kind: KindUsage, Op: op, Repo: norm.Repo,
			Message: fmt.Sprintf("шаблоны не совпали ни с одним файлом: %s (например: %s)",
				strings.Join(unmatched, ", "), previewPaths(available, 5)),
			Hint: "проверьте пути: список файлов репозитория доступен в GET /api/media/hf/files"}
	}
	if len(out) == 0 {
		return nil, &Error{Kind: KindUsage, Op: op, Repo: norm.Repo, Message: "источник не выбрал ни одного файла"}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// previewPaths — первые n путей для подсказки в ошибке.
func previewPaths(files []FileInfo, n int) string {
	if len(files) == 0 {
		return "(нет файлов)"
	}
	if n <= 0 || n > len(files) {
		n = len(files)
	}
	out := make([]string, 0, n)
	for _, f := range files[:n] {
		out = append(out, f.Path)
	}
	s := strings.Join(out, ", ")
	if len(files) > n {
		s += fmt.Sprintf(" и ещё %d", len(files)-n)
	}
	return s
}
