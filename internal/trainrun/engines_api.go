// engines_api.go — R845: HTTP-поверхность витрины движков.
//
//	GET  /api/train/engines           список: что образ умеет и чего не хватает
//	GET  /api/train/engines/{id}      карточка движка (+ пример данных, docs)
//	POST /api/train/engines/validate  dry-run: argv, проблемы, формат датасета
//
// ПОЧЕМУ validate — POST. Тело прогона (датасет, база, параметры, seq) длиннее
// URL, а dry-run обязан проверять РОВНО то, что уйдёт в прогон: GET с десятком
// параметров разошёлся бы с POST-контрактом задания.
//
// ЧЕГО ЗДЕСЬ НЕТ. Авторизации: она приходит функцией authorize из main.go, где
// уже есть правило токена воркера (одно правило на все ручки — иначе новая
// поверхность стала бы вторым, легко забытым исключением).
package trainrun

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// EngineRoutes — монтирует ручки движков и передаёт остальное next.
func EngineRoutes(next http.Handler, reg *Registry, authorize func(*http.Request) bool) http.Handler {
	mux := http.NewServeMux()
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if authorize != nil && !authorize(r) {
				writeEngineJSON(w, http.StatusUnauthorized, map[string]any{
					"error": map[string]string{"code": "unauthorized", "message": "нужен заголовок X-API-Token"},
				})
				return
			}
			h(w, r)
		}
	}

	mux.HandleFunc("/api/train/engines", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeEngineJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "use GET"})
			return
		}
		list := reg.List()
		ready := 0
		for _, e := range list {
			if e.Status == EngineReady {
				ready++
			}
		}
		payload := map[string]any{
			"active":  reg.ActiveID(),
			"total":   len(list),
			"ready":   ready,
			"engines": list,
			// Активный движок может не входить в реестр (mock-образ): страница
			// обязана это знать, иначе «активного нет в списке» выглядит поломкой.
			"activeKnown": reg.ActiveKnown(),
			// Почему свой движок не загрузился: «нет движка» и «движок сломан» —
			// разные состояния, и второе оператор обязан видеть.
			"customProblems": reg.CustomProblems(),
			// Путь к документации: странице нужен адрес, по которому она
			// откроет раздел про движок, а не «где-то в репозитории».
			"docs": "docs/features/trainer-engines.ru.md",
		}
		if !reg.ActiveKnown() {
			payload["activeNote"] = "активный движок " + reg.ActiveID() + " не входит в витрину: в этом образе прогоны синтетические"
		}
		writeEngineJSON(w, http.StatusOK, payload)
	}))
	mux.HandleFunc("/api/train/engines/", guard(func(w http.ResponseWriter, r *http.Request) {
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/train/engines/"), "/")
		if r.Method != http.MethodGet {
			writeEngineJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "use GET"})
			return
		}
		if rest == "" || strings.Contains(rest, "/") {
			writeEngineJSON(w, http.StatusNotFound, map[string]any{
				"error": map[string]string{"code": "not_found", "message": "нужен /api/train/engines/{id}"},
			})
			return
		}
		desc, ok := reg.Get(rest)
		if !ok {
			writeEngineJSON(w, http.StatusNotFound, map[string]any{
				"error": map[string]string{
					"code":    "engine_not_found",
					"message": "движок " + rest + " не объявлен (доступны: " + strings.Join(reg.IDs(), ", ") + ")",
				},
			})
			return
		}
		writeEngineJSON(w, http.StatusOK, map[string]any{
			"engine": desc,
			// Активен ли движок: страница показывает «будет запущен по умолчанию»
			// только у одного, а не у всех.
			"active": desc.ID == reg.ActiveID(),
		})
	}))

	mux.HandleFunc("/api/train/engines/validate", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeEngineJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "use POST"})
			return
		}
		body := make(map[string]any)
		if r.Body != nil {
			dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
			dec.UseNumber()
			if err := dec.Decode(&body); err != nil {
				writeEngineJSON(w, http.StatusBadRequest, map[string]any{
					"error": map[string]string{"code": "bad_json", "message": "тело должно быть JSON-объектом: " + err.Error()},
				})
				return
			}
		}
		id := engineIDFromBody(body, reg.ActiveID())
		// 200 даже при ok=false: «проверка состоялась, вот проблемы» — это не
		// ошибка HTTP, и страница должна показать список, а не «запрос упал».
		writeEngineJSON(w, http.StatusOK, reg.DryRun(r.Context(), id, body))
	}))

	mux.HandleFunc("/api/train/engines/custom", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeEngineJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "use POST"})
			return
		}
		var m EngineManifest
		if r.Body == nil {
			writeEngineJSON(w, http.StatusBadRequest, map[string]any{"error": "нужно тело engine.json"})
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		if err := dec.Decode(&m); err != nil {
			writeEngineJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_json", "message": "манифест не разобран: " + err.Error()},
			})
			return
		}
		hash, err := reg.SaveCustom(m)
		if err != nil {
			// 400: править нужно манифест, а не повторять запрос.
			writeEngineJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "manifest_invalid", "message": err.Error()},
			})
			return
		}
		writeEngineJSON(w, http.StatusOK, map[string]any{
			"id":             m.ID,
			"manifestHash":   hash,
			"note":           "движок сохранён и уже в реестре; прогон пойдёт им, когда он станет активным (TRAINER_ENGINE)",
			"customProblems": reg.CustomProblems(),
		})
	}))

	mux.HandleFunc("/api/train/engines/custom/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeEngineJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "use DELETE"})
			return
		}
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/train/engines/custom/"), "/")
		if id == "" || strings.Contains(id, "/") {
			writeEngineJSON(w, http.StatusNotFound, map[string]any{
				"error": map[string]string{"code": "not_found", "message": "нужен /api/train/engines/custom/{id}"},
			})
			return
		}
		if err := reg.DeleteCustom(id); err != nil {
			writeEngineJSON(w, http.StatusNotFound, map[string]any{
				"error": map[string]string{"code": "custom_not_found", "message": err.Error()},
			})
			return
		}
		writeEngineJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}))
	return muxWithFallback(mux, next)
}

// engineIDFromBody — движок из тела: engine, затем model (историческое поле
// страницы «Обучение»), иначе активный.
func engineIDFromBody(body map[string]any, active string) string {
	for _, key := range []string{"engine", "model"} {
		if v, ok := body[key].(string); ok {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return active
}

// muxWithFallback — mux, который отдаёт неизвестные пути next.
func muxWithFallback(mux *http.ServeMux, next http.Handler) http.Handler {
	if next == nil {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEnginePath(r.URL.Path) {
			mux.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isEnginePath — принадлежит ли путь этой поверхности.
func isEnginePath(path string) bool {
	return path == "/api/train/engines" || strings.HasPrefix(path, "/api/train/engines/")
}

func writeEngineJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
