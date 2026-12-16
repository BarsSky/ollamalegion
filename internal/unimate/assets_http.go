package unimate

// assets_http.go — HTTP-поверхность ригов-активов unimateworker:
//
//	GET    /api/unimate/assets
//	POST   /api/unimate/assets              multipart file=<rig>
//	GET    /api/unimate/assets/{id}
//	DELETE /api/unimate/assets/{id}
//	POST   /api/unimate/assets/{id}/preprocess
//	GET    /api/unimate/assets/{id}/files/{name}   (preview.png|summary.json, Range)
//
// Все ручки, как и остальная поверхность воркера, под X-API-Token (пустой
// токен — осознанный dev-режим на loopback).

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"ollama-loadbalancer/internal/genjob"
)

var assetIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// AssetsHandler — HTTP-слой ригов; состояние — в AssetStore.
type AssetsHandler struct {
	store *AssetStore
	reg   *Registry
	jobs  *genjob.Store
	token string
}

func NewAssetsHandler(store *AssetStore, reg *Registry, jobs *genjob.Store, token string) *AssetsHandler {
	return &AssetsHandler{store: store, reg: reg, jobs: jobs, token: token}
}

func (h *AssetsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		writeUnimateError(w, http.StatusUnauthorized, "unauthorized", "нужен заголовок X-API-Token")
		return
	}
	p := r.URL.Path
	if p == "/api/unimate/assets" {
		switch r.Method {
		case http.MethodGet:
			h.list(w, r)
		case http.MethodPost:
			h.upload(w, r)
		default:
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET или POST")
		}
		return
	}
	if !strings.HasPrefix(p, "/api/unimate/assets/") {
		writeUnimateError(w, http.StatusNotFound, "not_found", "неизвестный путь")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(p, "/api/unimate/assets/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || !assetIDRe.MatchString(parts[0]) {
		writeUnimateError(w, http.StatusNotFound, "not_found", "неизвестный актив")
		return
	}
	id := parts[0]
	switch {
	case len(parts) == 1:
		switch r.Method {
		case http.MethodGet:
			h.get(w, r, id)
		case http.MethodDelete:
			h.remove(w, r, id)
		default:
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET или DELETE")
		}
	case len(parts) == 2 && parts[1] == "preprocess":
		if r.Method != http.MethodPost {
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST")
			return
		}
		h.preprocess(w, r, id)
	case len(parts) == 3 && parts[1] == "files":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET")
			return
		}
		h.serveFile(w, r, id, parts[2])
	default:
		writeUnimateError(w, http.StatusNotFound, "not_found", "нужен /api/unimate/assets/{id}[/preprocess|/files/{name}]")
	}
}

func (h *AssetsHandler) authorized(r *http.Request) bool {
	if h.token == "" {
		return true
	}
	got := r.Header.Get("X-API-Token")
	if got == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(h.token)) == 1
}

func (h *AssetsHandler) list(w http.ResponseWriter, r *http.Request) {
	assets := h.store.List()
	writeUnimateJSON(w, http.StatusOK, map[string]any{"assets": assets, "total": len(assets)})
}

func (h *AssetsHandler) get(w http.ResponseWriter, r *http.Request, id string) {
	a, ok := h.store.Get(id)
	if !ok {
		writeUnimateError(w, http.StatusNotFound, "asset_not_found", "актив не найден")
		return
	}
	writeUnimateJSON(w, http.StatusOK, a)
}

func (h *AssetsHandler) upload(w http.ResponseWriter, r *http.Request) {
	if ct := strings.ToLower(r.Header.Get("Content-Type")); !strings.HasPrefix(ct, "multipart/form-data") {
		writeUnimateError(w, http.StatusBadRequest, "bad_upload", "ожидался multipart/form-data с полем file")
		return
	}
	// +4 МиБ на служебные поля multipart; сам файл ограничивает AssetStore
	// (UNIMATE_ASSETS_MAX_MB), чтобы лимит не зависел от заголовков клиента.
	r.Body = http.MaxBytesReader(w, r.Body, h.store.MaxBytes()+(4<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		writeUnimateError(w, http.StatusBadRequest, "bad_upload", "multipart: "+err.Error())
		return
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			status, code := http.StatusBadRequest, "bad_upload"
			if isBodyTooLarge(err) {
				status, code = http.StatusRequestEntityTooLarge, "asset_too_large"
			}
			writeUnimateError(w, status, code, "multipart: "+err.Error())
			return
		}
		if part.FormName() != "file" {
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 1<<20))
			_ = part.Close()
			continue
		}
		filename := part.FileName()
		if strings.TrimSpace(filename) == "" {
			_ = part.Close()
			writeUnimateError(w, http.StatusBadRequest, "bad_upload", "у поля file нет имени файла")
			return
		}
		card, err := h.store.Upload(filename, part)
		_ = part.Close()
		if err != nil {
			if isBodyTooLarge(err) {
				writeUnimateError(w, http.StatusRequestEntityTooLarge, "asset_too_large", "риг больше лимита")
				return
			}
			writeAssetError(w, err)
			return
		}
		writeUnimateJSON(w, http.StatusCreated, card)
		return
	}
	writeUnimateError(w, http.StatusBadRequest, "bad_upload", "в multipart нет поля file")
}

func (h *AssetsHandler) remove(w http.ResponseWriter, r *http.Request, id string) {
	if _, ok := h.store.Get(id); !ok {
		writeUnimateError(w, http.StatusNotFound, "asset_not_found", "актив не найден")
		return
	}
	// Актив, на который ссылается активное задание, не удаляем: иначе задание
	// упадёт «нет каталога» вместо внятной причины.
	if h.jobs != nil {
		for _, j := range h.jobs.List() {
			if j.State != genjob.StateQueued && j.State != genjob.StateRunning {
				continue
			}
			if stringFromAny(j.Params["assetId"]) == id {
				writeUnimateError(w, http.StatusConflict, "asset_in_use",
					"актив используется активным заданием "+j.ID+"; отмените его или дождитесь завершения")
				return
			}
		}
	}
	if err := h.store.Delete(id); err != nil {
		writeAssetError(w, err)
		return
	}
	writeUnimateJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

type preprocessBody struct {
	Annotation map[string]any `json:"annotation"`
	FaceR      string         `json:"faceR"`
	FaceL      string         `json:"faceL"`
	NoReview   *bool          `json:"noReview"`
	Engine     string         `json:"engine"`
}

func (h *AssetsHandler) preprocess(w http.ResponseWriter, r *http.Request, id string) {
	if _, ok := h.store.Get(id); !ok {
		writeUnimateError(w, http.StatusNotFound, "asset_not_found", "актив не найден")
		return
	}
	var body preprocessBody
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeUnimateError(w, http.StatusBadRequest, "bad_json", "тело должно быть JSON-объектом: "+err.Error())
			return
		}
	}
	noReview := true
	if body.NoReview != nil {
		noReview = *body.NoReview
	}
	engine, err := h.selectPreprocessEngine(body.Engine)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	card, perr := h.store.Preprocess(r.Context(), id, engine, PreprocessOptions{
		Annotation: body.Annotation,
		FaceR:      body.FaceR,
		FaceL:      body.FaceL,
		NoReview:   noReview,
	})
	if perr != nil {
		// Синхронная разметка: даже неудачный прогон возвращает карточку
		// (status=failed, error внутри), чтобы страница показала причину без
		// второго запроса. HTTP-ошибки — только для неверного запроса.
		if card.ID != "" && card.Status == AssetFailed {
			writeUnimateJSON(w, http.StatusOK, card)
			return
		}
		if card.ID != "" && card.Status == AssetUploaded && r.Context().Err() != nil {
			writeUnimateJSON(w, http.StatusOK, card)
			return
		}
		writeAssetError(w, perr)
		return
	}
	writeUnimateJSON(w, http.StatusOK, card)
}

func (h *AssetsHandler) selectPreprocessEngine(explicit string) (Engine, error) {
	if h.reg == nil {
		return nil, &Error{Status: 503, CodeName: "no_engine", Message: "реестр движков недоступен"}
	}
	if id := strings.TrimSpace(explicit); id != "" {
		e, ok := h.reg.Engine(id)
		if !ok {
			return nil, &Error{Status: 400, CodeName: "engine_not_found", Message: "движок " + id + " не объявлен или выключен"}
		}
		return e, nil
	}
	// Предпочитаем реальный http_json-движок, если он включён: разметка
	// должна идти в том окружении, где есть bpy. Если включена только
	// синтетика — она умеет mock-разметку.
	for _, e := range h.reg.Engines() {
		if e.Protocol() == ProtocolHTTPJSON {
			return e, nil
		}
	}
	engines := h.reg.Engines()
	if len(engines) == 0 {
		return nil, &Error{Status: 503, CodeName: "no_engine", Message: "нет включённых движков"}
	}
	return engines[0], nil
}

func (h *AssetsHandler) serveFile(w http.ResponseWriter, r *http.Request, id, name string) {
	if name != "preview.png" && name != "summary.json" {
		writeUnimateError(w, http.StatusNotFound, "file_not_found", "доступны только preview.png и summary.json")
		return
	}
	full, ok := h.store.AssetFile(id, name)
	if !ok {
		writeUnimateError(w, http.StatusNotFound, "file_not_found", "файл актива не найден")
		return
	}
	http.ServeFile(w, r, full)
}

func isBodyTooLarge(err error) bool {
	if err == nil {
		return false
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "request body too large")
}

func writeAssetError(w http.ResponseWriter, err error) {
	var ue *Error
	if errors.As(err, &ue) {
		status := ue.Status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		body := map[string]any{"code": ue.CodeName, "message": ue.Message}
		if ue.Hint != "" {
			body["hint"] = ue.Hint
		}
		writeUnimateJSON(w, status, map[string]any{"error": body})
		return
	}
	writeUnimateError(w, http.StatusInternalServerError, "error", err.Error())
}
