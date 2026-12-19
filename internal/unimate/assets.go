package unimate

// assets.go — риги-активы unimateworker: загрузка, хранение, разметка,
// удаление и безопасная отдача файлов.
//
// Каталог актива: <assetsDir>/<assetId>/
//
//	asset.json      карточка (переживает рестарт воркера)
//	upload.<ext>    загруженный риг (glb/gltf/fbx)
//	cond.npy        результат rig_preprocess
//	<name>.glb      канонический риг
//	preview.png     превью разметки
//	summary.json    что сделано и что проверять
//	annotation.json (если передан при разметке)
//
// БЕЗОПАСНОСТЬ. Имя файла санитизируется, id генерируется сервером, каталог
// актива — только <assetsDir>/<id>; пути клиента нигде не используются как
// путь на диске. Наружу отдаются только preview.png и summary.json.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/strutil"
)

// Статусы актива — часть контракта страницы.
const (
	AssetUploaded      = "uploaded"
	AssetPreprocessing = "preprocessing"
	AssetPreprocessed  = "preprocessed"
	AssetFailed        = "failed"
)

// AssetError — ошибка в карточке актива (code/message).
type AssetError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Asset — карточка рига. JSON-форма отдаётся клиенту как есть.
type Asset struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Format     string            `json:"format"`
	Status     string            `json:"status"`
	Joints     int               `json:"joints"`
	FacePair   string            `json:"facePair,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
	UpdatedAt  time.Time         `json:"updatedAt,omitempty"`
	Bytes      int64             `json:"bytes,omitempty"`
	UploadName string            `json:"uploadName,omitempty"`
	Error      *AssetError       `json:"error,omitempty"`
	Summary    map[string]any    `json:"summary,omitempty"`
	Files      map[string]string `json:"files,omitempty"`
	// RigName — имя канонического рига из summary.json (вход <name>.glb и
	// engine-протокола assetName). Может отличаться от имени файла: rig_preprocess
	// заменяет дефисы/пробелы на '_'.
	RigName string `json:"rigName,omitempty"`
}

// cloneAsset — копия карточки, чтобы вызывающий не менял состояние хранилища.
func cloneAsset(a Asset) Asset {
	out := a
	if a.Error != nil {
		e := *a.Error
		out.Error = &e
	}
	if a.Summary != nil {
		out.Summary = make(map[string]any, len(a.Summary))
		for k, v := range a.Summary {
			out.Summary[k] = v
		}
	}
	if a.Files != nil {
		out.Files = make(map[string]string, len(a.Files))
		for k, v := range a.Files {
			out.Files[k] = v
		}
	}
	return out
}

// AssetStore — хранилище активов на диске.
type AssetStore struct {
	root      string
	maxBytes  int64
	maxAssets int

	mu      sync.RWMutex
	assets  map[string]*Asset
	order   []string
	pending int // загрузки, уже резервирующие место, но ещё не в assets
}

// AssetOptions — лимиты хранилища.
type AssetOptions struct {
	MaxBytes  int64
	MaxAssets int
}

// PreprocessOptions — тело POST /api/unimate/assets/{id}/preprocess.
type PreprocessOptions struct {
	Annotation map[string]any
	FaceR      string
	FaceL      string
	NoReview   bool
	JobID      string
}

// NewAssetStore открывает/создаёт каталог активов и восстанавливает карточки.
func NewAssetStore(root string, opts AssetOptions) (*AssetStore, error) {
	if strings.TrimSpace(root) == "" {
		root = "./data/unimate-assets"
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = int64(DefaultMaxAssetMB) << 20
	}
	if opts.MaxAssets <= 0 {
		opts.MaxAssets = DefaultAssetCountLimit
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("каталог активов %s: %w", abs, err)
	}
	s := &AssetStore{
		root:      abs,
		maxBytes:  opts.MaxBytes,
		maxAssets: opts.MaxAssets,
		assets:    map[string]*Asset{},
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	changed := false
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		id := ent.Name()
		raw, err := os.ReadFile(filepath.Join(abs, id, "asset.json"))
		if err != nil {
			continue
		}
		var a Asset
		if err := json.Unmarshal(raw, &a); err != nil || a.ID == "" {
			continue
		}
		if a.ID != id {
			continue
		}
		if a.Status == AssetPreprocessing {
			a.Status = AssetFailed
			a.Error = &AssetError{Code: "interrupted", Message: "воркер был перезапущен во время разметки; запустите разметку снова"}
			a.UpdatedAt = now
			changed = true
		}
		cp := a
		s.assets[cp.ID] = &cp
		s.order = append(s.order, cp.ID)
	}
	if changed {
		for _, id := range s.order {
			_ = s.saveLocked(s.assets[id])
		}
	}
	return s, nil
}

func (s *AssetStore) assetDir(id string) string { return filepath.Join(s.root, id) }

// Dir — каталог актива (для движка и чтения summary). Наружу (в API) не
// отдаётся: клиент получает только id и разрешённые файлы.
func (s *AssetStore) Dir(id string) string { return s.assetDir(id) }

// MaxBytes — лимит одного файла рига (для ограничителя тела HTTP-запроса).
func (s *AssetStore) MaxBytes() int64 { return s.maxBytes }

// Upload — сохранить загруженный риг. Регистрирует актив только после
// проверки расширения, магических байтов и размера.
func (s *AssetStore) Upload(filename string, r io.Reader) (Asset, error) {
	base := filepath.Base(strings.ReplaceAll(filename, "\\", "/"))
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(base), "."))
	switch ext {
	case "glb", "gltf", "fbx":
	default:
		return Asset{}, &Error{Status: 400, CodeName: "bad_asset", Message: "ожидался риг .glb, .gltf или .fbx"}
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	name := SafeName(stem)
	if name == "" {
		name = "rig"
	}

	s.mu.Lock()
	if len(s.assets)+s.pending >= s.maxAssets {
		s.mu.Unlock()
		return Asset{}, &Error{Status: 409, CodeName: "assets_limit", Message: fmt.Sprintf("достигнут лимит активов: %d", s.maxAssets)}
	}
	id, err := s.newIDLocked(name)
	if err != nil {
		s.mu.Unlock()
		return Asset{}, err
	}
	dir := s.assetDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.mu.Unlock()
		return Asset{}, &Error{Status: 500, CodeName: "upload_failed", Message: "каталог актива: " + err.Error()}
	}
	// Резервируем место в лимите на время записи файла; id уже зарезервирован
	// созданным каталогом.
	s.pending++
	s.mu.Unlock()

	releasePending := func() {
		s.mu.Lock()
		if s.pending > 0 {
			s.pending--
		}
		s.mu.Unlock()
	}
	uploadPath := filepath.Join(dir, "upload."+ext)
	limited := io.LimitReader(r, s.maxBytes+1)
	st, err := writeLimited(uploadPath, limited)
	if err != nil {
		releasePending()
		_ = os.RemoveAll(dir)
		return Asset{}, &Error{Status: 500, CodeName: "upload_failed", Message: "запись рига: " + err.Error()}
	}
	if st > s.maxBytes {
		releasePending()
		_ = os.RemoveAll(dir)
		return Asset{}, &Error{Status: 413, CodeName: "asset_too_large",
			Message: fmt.Sprintf("риг больше лимита %d МБ", s.maxBytes>>20)}
	}
	if err := validateRigFile(uploadPath, ext); err != nil {
		releasePending()
		_ = os.RemoveAll(dir)
		return Asset{}, &Error{Status: 400, CodeName: "bad_asset", Message: err.Error()}
	}
	now := time.Now().UTC()
	a := &Asset{
		ID:         id,
		Name:       name,
		Format:     ext,
		Status:     AssetUploaded,
		CreatedAt:  now,
		UpdatedAt:  now,
		Bytes:      st,
		UploadName: base,
		RigName:    name,
	}
	s.mu.Lock()
	if s.pending > 0 {
		s.pending--
	}
	s.assets[id] = a
	s.order = append(s.order, id)
	if err := s.saveLocked(a); err != nil {
		delete(s.assets, id)
		s.order = s.order[:len(s.order)-1]
		s.mu.Unlock()
		_ = os.RemoveAll(dir)
		return Asset{}, &Error{Status: 500, CodeName: "upload_failed", Message: "карточка актива: " + err.Error()}
	}
	out := cloneAsset(*a)
	s.mu.Unlock()
	return s.withFiles(out), nil
}

// newIDLocked — id вида humanoid-3f2a.
func (s *AssetStore) newIDLocked(name string) (string, error) {
	slug := slugID(name)
	if slug == "" {
		slug = "rig"
	}
	for i := 0; i < 32; i++ {
		var b [2]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", &Error{Status: 500, CodeName: "upload_failed", Message: "генерация id: " + err.Error()}
		}
		id := slug + "-" + hex.EncodeToString(b[:])
		if _, exists := s.assets[id]; exists {
			continue
		}
		if _, err := os.Stat(s.assetDir(id)); err == nil {
			continue
		}
		return id, nil
	}
	return "", &Error{Status: 500, CodeName: "upload_failed", Message: "не удалось подобрать уникальный id"}
}

var idSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugID(name string) string {
	s := strings.ToLower(name)
	s = idSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

func writeLimited(path string, r io.Reader) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil {
		return n, copyErr
	}
	return n, closeErr
}

// validateRigFile — расширение + магические байты.
func validateRigFile(path, ext string) error {
	switch ext {
	case "glb":
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := ParseGLB(data)
		if err != nil {
			return fmt.Errorf("GLB не читается: %v", err)
		}
		if !strings.HasPrefix(info.Asset.Version, "2.") {
			return fmt.Errorf("GLB: asset.version=%q, ожидался glTF 2.x", info.Asset.Version)
		}
		return nil
	case "gltf":
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := ParseGLTFBytes(data)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(info.Asset.Version, "2.") {
			return fmt.Errorf("glTF: asset.version=%q, ожидался glTF 2.x", info.Asset.Version)
		}
		return nil
	case "fbx":
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) < 12 {
			return errors.New("FBX слишком короткий")
		}
		head := data
		if len(head) > 1024 {
			head = head[:1024]
		}
		if bytes.Contains(head, []byte("Kaydara FBX Binary")) {
			return nil
		}
		text := strings.TrimPrefix(strings.TrimSpace(string(bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF}))), "\x00")
		if strings.HasPrefix(text, "; FBX") || strings.Contains(text, "FBXHeaderExtension") {
			return nil
		}
		return errors.New("файл не похож на FBX (нет магии Kaydara или ASCII-заголовка ; FBX)")
	}
	return errors.New("неизвестный формат рига")
}

// List — карточки активов, свежие первыми.
func (s *AssetStore) List() []Asset {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Asset, 0, len(s.order))
	for i := len(s.order) - 1; i >= 0; i-- {
		if a, ok := s.assets[s.order[i]]; ok {
			out = append(out, s.withFiles(cloneAsset(*a)))
		}
	}
	return out
}

// Get — карточка актива.
func (s *AssetStore) Get(id string) (Asset, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.assets[id]
	if !ok {
		return Asset{}, false
	}
	return s.withFiles(cloneAsset(*a)), true
}

// withFiles — ссылки на разрешённые к отдаче файлы актива.
func (s *AssetStore) withFiles(a Asset) Asset {
	dir := s.assetDir(a.ID)
	files := map[string]string{}
	if _, err := os.Stat(filepath.Join(dir, "preview.png")); err == nil {
		files["preview"] = "preview.png"
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.json")); err == nil {
		files["summary"] = "summary.json"
	}
	if len(files) > 0 {
		a.Files = files
	} else {
		a.Files = nil
	}
	return a
}

// Delete — удалить актив и его файлы. Во время разметки удалять нельзя.
func (s *AssetStore) Delete(id string) error {
	s.mu.Lock()
	a, ok := s.assets[id]
	if !ok {
		s.mu.Unlock()
		return &Error{Status: 404, CodeName: "asset_not_found", Message: "актив не найден"}
	}
	if a.Status == AssetPreprocessing {
		s.mu.Unlock()
		return &Error{Status: 409, CodeName: "asset_busy", Message: "актив сейчас размечается"}
	}
	delete(s.assets, id)
	kept := s.order[:0]
	for _, x := range s.order {
		if x != id {
			kept = append(kept, x)
		}
	}
	s.order = kept
	s.mu.Unlock()
	if err := os.RemoveAll(s.assetDir(id)); err != nil {
		return &Error{Status: 500, CodeName: "delete_failed", Message: err.Error()}
	}
	return nil
}

// AssetFile — разрешённый к отдаче файл актива (только preview.png/summary.json).
func (s *AssetStore) AssetFile(id, name string) (string, bool) {
	if name != "preview.png" && name != "summary.json" {
		return "", false
	}
	s.mu.RLock()
	_, ok := s.assets[id]
	s.mu.RUnlock()
	if !ok {
		return "", false
	}
	full := filepath.Join(s.assetDir(id), name)
	if st, err := os.Stat(full); err != nil || st.IsDir() {
		return "", false
	}
	return full, true
}

// copyPreprocessOutputs переносит результаты движка из чистого output-dir в
// каталог актива, не трогая загруженный upload.* и карточку asset.json.
func copyPreprocessOutputs(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || strings.HasPrefix(name, "upload.") || name == "asset.json" {
			continue
		}
		src := filepath.Join(srcDir, name)
		dst := filepath.Join(dstDir, name)
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		tmp := dst + ".tmp"
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, cpErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if cpErr != nil {
			_ = os.Remove(tmp)
			return cpErr
		}
		if closeErr != nil {
			_ = os.Remove(tmp)
			return closeErr
		}
		// os.Rename поверх существующего файла на Windows не заменяет его.
		_ = os.Remove(dst)
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return nil
}

// Preprocess запускает/повторяет разметку рига выбранным движком. Возвращает
// карточку (в т.ч. со статусом failed) и ошибку; вызывающий показывает карточку
// клиенту. Во время разметки актив помечается preprocessing.
func (s *AssetStore) Preprocess(ctx context.Context, id string, engine Engine, opts PreprocessOptions) (Asset, error) {
	if opts.Annotation != nil && (strings.TrimSpace(opts.FaceR) != "" || strings.TrimSpace(opts.FaceL) != "") {
		return Asset{}, &Error{Status: 400, CodeName: "bad_request",
			Message: "annotation и faceR/faceL взаимоисключающие: annotation уже содержит пару"}
	}
	if (strings.TrimSpace(opts.FaceR) == "") != (strings.TrimSpace(opts.FaceL) == "") {
		return Asset{}, &Error{Status: 400, CodeName: "bad_request", Message: "faceR и faceL задаются только парой"}
	}
	if engine == nil {
		return Asset{}, &Error{Status: 503, CodeName: "no_engine", Message: "нет включённого движка для разметки"}
	}

	s.mu.Lock()
	a, ok := s.assets[id]
	if !ok {
		s.mu.Unlock()
		return Asset{}, &Error{Status: 404, CodeName: "asset_not_found", Message: "актив не найден"}
	}
	if a.Status == AssetPreprocessing {
		s.mu.Unlock()
		return Asset{}, &Error{Status: 409, CodeName: "asset_busy", Message: "актив уже размечается"}
	}
	a.Status = AssetPreprocessing
	a.Error = nil
	a.UpdatedAt = time.Now().UTC()
	_ = s.saveLocked(a)
	snapshot := cloneAsset(*a)
	s.mu.Unlock()

	dir := s.assetDir(id)
	uploadPath := filepath.Join(dir, "upload."+snapshot.Format)
	if opts.Annotation != nil {
		raw, err := json.MarshalIndent(opts.Annotation, "", "  ")
		if err != nil {
			s.finishPreprocess(id, AssetFailed, &AssetError{Code: "bad_annotation", Message: err.Error()}, nil, "", 0, "")
			return s.failPreprocessResult(id)
		}
		if err := os.WriteFile(filepath.Join(dir, "annotation.json"), raw, 0o644); err != nil {
			s.finishPreprocess(id, AssetFailed, &AssetError{Code: "preprocess_failed", Message: "annotation.json: " + err.Error()}, nil, "", 0, "")
			return s.failPreprocessResult(id)
		}
	}

	// R911: rig_preprocess отказывается писать в каталог, где уже лежит не его
	// вывод (upload.glb). Движок получает чистый временный output-dir, а готовые
	// файлы переносятся в каталог актива — контракт «файлы в AssetDir» сохраняется
	// и для mock, и для реального UniMate.
	outDir, err := os.MkdirTemp(dir, ".preprocess-")
	if err != nil {
		s.finishPreprocess(id, AssetFailed, &AssetError{Code: "preprocess_failed", Message: "output-dir: " + err.Error()}, nil, "", 0, "")
		return s.failPreprocessResult(id)
	}
	defer os.RemoveAll(outDir)

	req := PreprocessRequest{
		JobID:      opts.JobID,
		AssetDir:   outDir,
		AssetName:  snapshot.RigName,
		InputPath:  uploadPath,
		Annotation: opts.Annotation,
		FaceR:      strings.TrimSpace(opts.FaceR),
		FaceL:      strings.TrimSpace(opts.FaceL),
		NoReview:   opts.NoReview,
	}
	err = engine.Preprocess(ctx, req)
	if ctx.Err() != nil {
		// Отмена/остановка: актив снова можно размечать, а не «failed».
		s.finishPreprocess(id, AssetUploaded, nil, nil, "", 0, "")
		cur, _ := s.Get(id)
		return cur, ctx.Err()
	}
	if err != nil {
		code := CodeOf(err)
		if code == "" || code == "error" {
			code = "preprocess_failed"
		}
		s.finishPreprocess(id, AssetFailed, &AssetError{Code: code, Message: err.Error()}, nil, "", 0, "")
		return s.failPreprocessResult(id)
	}
	if err := copyPreprocessOutputs(outDir, dir); err != nil {
		s.finishPreprocess(id, AssetFailed, &AssetError{Code: "preprocess_failed", Message: "перенос результатов: " + err.Error()}, nil, "", 0, "")
		return s.failPreprocessResult(id)
	}

	summary, sumErr := readSummaryMap(filepath.Join(dir, "summary.json"))
	if sumErr != nil {
		s.finishPreprocess(id, AssetFailed, &AssetError{Code: "preprocess_failed", Message: "summary.json: " + sumErr.Error()}, nil, "", 0, "")
		return s.failPreprocessResult(id)
	}
	rigName := SafeName(stringFromAny(summary["name"]))
	if rigName == "" {
		rigName = snapshot.RigName
	}
	if _, err := os.Stat(filepath.Join(dir, "cond.npy")); err != nil {
		s.finishPreprocess(id, AssetFailed, &AssetError{Code: "preprocess_failed", Message: "rig_preprocess не создал cond.npy"}, nil, "", 0, "")
		return s.failPreprocessResult(id)
	}
	if _, err := os.Stat(filepath.Join(dir, rigName+".glb")); err != nil {
		msg := "rig_preprocess не создал канонический " + rigName + ".glb"
		if reason := stringFromAny(summary["canonical_glb_error"]); reason != "" {
			msg += ": " + reason
		}
		s.finishPreprocess(id, AssetFailed, &AssetError{Code: "preprocess_failed", Message: msg}, nil, "", 0, "")
		return s.failPreprocessResult(id)
	}
	joints := intFromAny(summary["n_joints"])
	if joints <= 0 {
		joints = intFromAny(summary["n_joints_export"])
	}
	facePair := facePairFromSummary(summary)
	filtered := filterSummary(summary)
	s.finishPreprocess(id, AssetPreprocessed, nil, filtered, rigName, joints, facePair)
	cur, _ := s.Get(id)
	return cur, nil
}

func (s *AssetStore) failPreprocessResult(id string) (Asset, error) {
	cur, ok := s.Get(id)
	if !ok {
		return Asset{}, &Error{Status: 404, CodeName: "asset_not_found", Message: "актив не найден"}
	}
	if cur.Error != nil {
		return cur, &Error{Status: 200, CodeName: cur.Error.Code, Message: cur.Error.Message}
	}
	return cur, nil
}

func (s *AssetStore) finishPreprocess(id, status string, aerr *AssetError, summary map[string]any, rigName string, joints int, facePair string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.assets[id]
	if !ok {
		return
	}
	a.Status = status
	a.Error = aerr
	a.UpdatedAt = time.Now().UTC()
	if status == AssetPreprocessed {
		a.Summary = summary
		if rigName != "" {
			a.RigName = rigName
		}
		a.Joints = joints
		a.FacePair = facePair
	} else {
		// Неудачная/отменённая разметка не должна оставлять прошлый успех:
		// карточка с status=failed и старыми joints/facePair вводила бы в
		// заблуждение. Файлы до повторной разметки доступны, но статус честный.
		a.Summary = nil
		a.Joints = 0
		a.FacePair = ""
		if rigName != "" && status == AssetFailed {
			a.RigName = rigName
		}
	}
	_ = s.saveLocked(a)
}

func (s *AssetStore) saveLocked(a *Asset) error {
	if a == nil {
		return errors.New("nil asset")
	}
	dir := s.assetDir(a.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "asset.json.tmp")
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "asset.json"))
}

func readSummaryMap(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("пустой JSON")
	}
	return m, nil
}

// filterSummary — только то, что имеет смысл в карточке; полный summary.json
// доступен по ссылке files.summary (там могут быть пути воркера, их наружу не
// выносим).
func filterSummary(raw map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{
		"name", "profile", "animated", "n_joints_export", "n_joints",
		"model_joint_limit", "face_pair", "notes", "n_clips", "dropped_translation",
		"annotation_notes", "stats_dataset",
	} {
		if v, ok := raw[k]; ok {
			out[k] = v
		}
	}
	return out
}

func stringFromAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func intFromAny(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(x), "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// facePairFromSummary вытаскивает пару «левая/правая» из summary.json
// rig_preprocess. Поддерживаются обе формы: {r_hip:{raw,clean}, l_hip:...} и
// {right,left}, а также строка.
func facePairFromSummary(raw map[string]any) string {
	fp, ok := raw["face_pair"]
	if !ok || fp == nil {
		return ""
	}
	if s, ok := fp.(string); ok {
		return strings.TrimSpace(s)
	}
	m, ok := fp.(map[string]any)
	if !ok {
		return ""
	}
	left, right := "", ""
	if r, ok := m["r_hip"].(map[string]any); ok {
		right = strutil.FirstNonEmptyTrimmed(stringFromAny(r["clean"]), stringFromAny(r["raw"]))
	}
	if l, ok := m["l_hip"].(map[string]any); ok {
		left = strutil.FirstNonEmptyTrimmed(stringFromAny(l["clean"]), stringFromAny(l["raw"]))
	}
	if left == "" {
		left = strutil.FirstNonEmptyTrimmed(stringFromAny(m["left"]), stringFromAny(m["l_hip"]))
	}
	if right == "" {
		right = strutil.FirstNonEmptyTrimmed(stringFromAny(m["right"]), stringFromAny(m["r_hip"]))
	}
	if left == "" || right == "" {
		return ""
	}
	return compactFacePair(left, right)
}

// compactFacePair — «Left/Right Thigh» для пары Left Thigh / Right Thigh,
// иначе «Left ... / Right ...».
func compactFacePair(left, right string) string {
	if lpart, ok := strings.CutPrefix(left, "Left "); ok {
		if rpart, ok2 := strings.CutPrefix(right, "Right "); ok2 && lpart == rpart {
			return "Left/Right " + lpart
		}
	}
	return left + " / " + right
}
