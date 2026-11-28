package mediaengine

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

// Admin — служебная поверхность движков медиа-воркера:
//
//	GET  /api/media/engines               список движков + живая health-проба
//	POST /api/media/engines/{id}/load     загрузить модель (если движок умеет)
//	POST /api/media/engines/{id}/unload   выгрузить модель
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ПОВЕРХНОСТЬ, А НЕ В genapi. genapi — общий контракт заданий
// для медиа и тренера (очередь, прогресс, отмена, артефакты). Загрузка модели в
// движок к заданиям отношения не имеет: у тренера нет движка вовсе. Держать её
// в общем каркасе значило бы обещать ручку сервису, который её не выполняет.
//
// ПОЧЕМУ health ПРОБУЕТСЯ ЗДЕСЬ, А НЕ В capabilities. capabilities опрашивает
// балансер каждые 30 с (VRAM-гейт); синхронная проба трёх движков внутри неё
// добавила бы секунды к каждому запросу. Список движков — диагностическая
// ручка для человека, ей можно подождать 2 секунды и сказать правду.
const engineHealthTimeout = 2 * time.Second

// Admin — обработчик служебной поверхности движков.
type Admin struct {
	reg   *Registry
	token string
}

// NewAdmin — обработчик для реестра движков. Пустой token — dev-режим без
// авторизации (как у genapi: контейнер на loopback, токен не задан).
func NewAdmin(reg *Registry, token string) *Admin {
	return &Admin{reg: reg, token: token}
}

func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		writeAdminError(w, http.StatusUnauthorized, "unauthorized", "нужен заголовок X-API-Token")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/media/engines"), "/")
	switch {
	case rest == "":
		if r.Method != http.MethodGet {
			writeAdminError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET")
			return
		}
		a.list(w, r)
	case strings.HasSuffix(rest, "/load") || strings.HasSuffix(rest, "/unload"):
		if r.Method != http.MethodPost {
			writeAdminError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST")
			return
		}
		id := strings.TrimSuffix(strings.TrimSuffix(rest, "/load"), "/unload")
		op := "load"
		if strings.HasSuffix(rest, "/unload") {
			op = "unload"
		}
		a.lifecycle(w, r, strings.Trim(id, "/"), op)
	default:
		writeAdminError(w, http.StatusNotFound, "not_found", "нужен /api/media/engines[/{id}/load|unload]")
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
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// list — движки с живой health-пробой. Пробы идут параллельно: последовательные
// 3 × 2 c — это шесть секунд ожидания в UI ради трёх запросов.
func (a *Admin) list(w http.ResponseWriter, r *http.Request) {
	engines := a.reg.Engines()
	health := make([]engineHealth, len(engines))
	var wg sync.WaitGroup
	for i, e := range engines {
		wg.Add(1)
		go func(i int, e Engine) {
			defer wg.Done()
			ctx, cancel := contextWithTimeout(r, engineHealthTimeout)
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
			"models":           e.Models(),
			// Счётчики прогонов (stats.go): runs/failed/avgMs/lastErrorCode.
			// Рядом с живой пробой, потому что вопросы разные: проба отвечает
			// «жив ли», счётчики — «как он работал».
			"stats": a.reg.RunStats(e.ID()),
		}
		if health[i].Error != "" {
			item["healthError"] = health[i].Error
		}
		if spec.Endpoint != "" {
			item["endpoint"] = spec.Endpoint
		}
		out = append(out, item)
	}
	for _, spec := range a.reg.Disabled() {
		out = append(out, map[string]any{
			"id":               spec.ID,
			"kind":             spec.Kind,
			"protocol":         spec.Protocol,
			"status":           "disabled",
			"cancelGenerating": spec.CancelGenerating,
			"models":           spec.Models,
			// Выключенный движок прогонов не имеет by definition, но форма
			// ответа одна: клиенту не нужно проверять наличие поля.
			"stats": EngineRunStats{},
		})
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"engines": out,
		"total":   len(out),
		"source":  a.reg.Source(),
	})
}

// lifecycle — load/unload модели. Модель берётся из тела {"model": "..."}; без
// неё — модель по умолчанию движка (самая частая операция: «прогреть движок»).
func (a *Admin) lifecycle(w http.ResponseWriter, r *http.Request, id, op string) {
	engine, ok := a.reg.Engine(id)
	if !ok {
		writeAdminError(w, http.StatusNotFound, "engine_not_found", "движок "+id+" не объявлен или выключен")
		return
	}
	body := make(map[string]any)
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
		_ = dec.Decode(&body) // пустое тело — норма: берём модель по умолчанию
	}
	model, _ := body["model"].(string)
	if strings.TrimSpace(model) == "" {
		if def, ok := engine.DefaultModel(); ok {
			model = def.ID
		}
	}
	if model == "" {
		writeAdminError(w, http.StatusBadRequest, "model_required", "у движка нет модели по умолчанию — укажите model")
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
		writeAdminError(w, http.StatusNotImplemented, "lifecycle_unsupported",
			"движок "+id+" не управляет загрузкой модели (грузит её сам)")
	case err != nil:
		writeAdminError(w, http.StatusBadGateway, "lifecycle_failed", err.Error())
	default:
		writeAdminJSON(w, http.StatusOK, map[string]any{
			"engine": id, "model": model, "op": op, "status": "ok",
		})
	}
}

func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

func writeAdminJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeAdminError(w http.ResponseWriter, status int, code, message string) {
	writeAdminJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
