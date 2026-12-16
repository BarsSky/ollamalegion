package unimate

// admin.go — служебная поверхность unimateworker:
//
//	GET  /api/unimate/engines              список движков + живая health-проба
//	POST /api/unimate/engines/{id}/load    загрузить модель (если движок умеет)
//	POST /api/unimate/engines/{id}/unload  выгрузить модель
//	GET  /api/unimate/models               все модели + состояние весов
//
// Health-проба синхронная (2 с на движок, параллельно) и только по запросу
// оператора — capabilities её не делает, иначе VRAM-гейт балансера платил бы
// секунды за чужую диагностику.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const engineHealthTimeout = 2 * time.Second

// Admin — обработчик служебной поверхности движков и моделей.
type Admin struct {
	reg   *Registry
	token string
}

func NewAdmin(reg *Registry, token string) *Admin {
	return &Admin{reg: reg, token: token}
}

func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		writeUnimateError(w, http.StatusUnauthorized, "unauthorized", "нужен заголовок X-API-Token")
		return
	}
	switch {
	case r.URL.Path == "/api/unimate/models":
		if r.Method != http.MethodGet {
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET")
			return
		}
		writeUnimateJSON(w, http.StatusOK, a.reg.ModelsView())
	case r.URL.Path == "/api/unimate/engines":
		if r.Method != http.MethodGet {
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET")
			return
		}
		a.list(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/unimate/engines/"):
		if r.Method != http.MethodPost {
			writeUnimateError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST")
			return
		}
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/unimate/engines/"), "/")
		id, op, ok := strings.Cut(rest, "/")
		if !ok || (op != "load" && op != "unload") {
			writeUnimateError(w, http.StatusNotFound, "not_found", "нужен /api/unimate/engines/{id}/load|unload")
			return
		}
		a.lifecycle(w, r, id, op)
	default:
		writeUnimateError(w, http.StatusNotFound, "not_found", "нужен /api/unimate/engines[/{id}/load|unload] или /api/unimate/models")
	}
}

func (a *Admin) authorized(r *http.Request) bool {
	if a.token == "" {
		return true
	}
	got := r.Header.Get("X-API-Token")
	if got == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) == 1
}

type engineHealth struct {
	Status string
	Error  string
}

func (a *Admin) list(w http.ResponseWriter, r *http.Request) {
	engines := a.reg.Engines()
	health := make([]engineHealth, len(engines))
	var wg sync.WaitGroup
	for i, e := range engines {
		wg.Add(1)
		go func(i int, e Engine) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), engineHealthTimeout)
			defer cancel()
			if err := e.Health(ctx); err != nil {
				health[i] = engineHealth{Status: "unreachable", Error: err.Error()}
				return
			}
			health[i] = engineHealth{Status: "ready"}
		}(i, e)
	}
	wg.Wait()

	out := make([]map[string]any, 0, len(engines)+len(a.reg.Disabled()))
	for i, e := range engines {
		spec := e.Spec()
		item := map[string]any{
			"id":               e.ID(),
			"kind":             e.Kind(),
			"protocol":         e.Protocol(),
			"status":           health[i].Status,
			"cancelGenerating": e.CancelGenerating(),
			"lifecycle":        spec.Lifecycle,
			"models":           e.Models(),
			"stats":            a.reg.RunStats(e.ID()),
		}
		if health[i].Error != "" {
			item["healthError"] = health[i].Error
		}
		if spec.Endpoint != "" {
			item["endpoint"] = spec.Endpoint
		}
		if spec.TimeoutSec > 0 {
			item["timeoutSec"] = spec.TimeoutSec
		}
		out = append(out, item)
	}
	for _, spec := range a.reg.Disabled() {
		item := map[string]any{
			"id":               spec.ID,
			"kind":             spec.Kind,
			"protocol":         spec.Protocol,
			"status":           "disabled",
			"cancelGenerating": spec.CancelGenerating,
			"lifecycle":        spec.Lifecycle,
			"models":           spec.Models,
			"stats":            EngineRunStats{},
		}
		if spec.Endpoint != "" {
			item["endpoint"] = spec.Endpoint
		}
		out = append(out, item)
	}
	writeUnimateJSON(w, http.StatusOK, map[string]any{
		"engines": out,
		"total":   len(out),
		"source":  a.reg.Source(),
	})
}

func (a *Admin) lifecycle(w http.ResponseWriter, r *http.Request, id, op string) {
	engine, ok := a.reg.Engine(id)
	if !ok {
		writeUnimateError(w, http.StatusNotFound, "engine_not_found", "движок "+id+" не объявлен или выключен")
		return
	}
	body := make(map[string]any)
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
		_ = dec.Decode(&body) // пустое тело — норма: модель по умолчанию
	}
	model := strings.TrimSpace(stringFromAny(body["model"]))
	if model == "" {
		if def, ok := engine.DefaultModel(); ok {
			model = def.ID
		}
	}
	if model == "" {
		writeUnimateError(w, http.StatusBadRequest, "model_required", "у движка нет модели по умолчанию — укажите model")
		return
	}
	var err error
	if op == "load" {
		err = engine.Load(r.Context(), model)
	} else {
		err = engine.Unload(r.Context(), model)
	}
	switch {
	case errors.Is(err, ErrLifecycleUnsupported):
		writeUnimateError(w, http.StatusNotImplemented, "lifecycle_unsupported",
			"движок "+id+" не управляет загрузкой модели (грузит её сам)")
	case err != nil:
		writeUnimateError(w, http.StatusBadGateway, "lifecycle_failed", err.Error())
	default:
		writeUnimateJSON(w, http.StatusOK, map[string]any{
			"engine": id, "model": model, "op": op, "status": "ok",
		})
	}
}

func writeUnimateJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeUnimateError(w http.ResponseWriter, status int, code, message string) {
	writeUnimateJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
