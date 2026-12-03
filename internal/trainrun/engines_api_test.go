// engines_api_test.go — R845: HTTP-витрина движков.
//
// ЧТО СТЕРЕЖЁТ. Страница «Обучение» обязана получать: список с честными
// статусами, карточку движка и dry-run с СOБРАННЫМ argv. И ни одна ручка не
// должна открываться без токена — иначе витрина стала бы вторым, забытым
// исключением из правила авторизации воркера.
package trainrun

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const enginesTestToken = "train-token-r845"

// engineSurfaceR845 — поверхность с fallback-обработчиком, как в main.go.
func engineSurfaceR845(t *testing.T) (http.Handler, *Registry) {
	t.Helper()
	fx := newEngineFixtureR845(t)
	reg := NewRegistry(fx.settings)
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("fallback:" + r.URL.Path))
	})
	h := EngineRoutes(fallback, reg, func(r *http.Request) bool {
		return r.Header.Get("X-API-Token") == enginesTestToken
	})
	return h, reg
}

func engineCallR845(t *testing.T, h http.Handler, method, path, body string, withToken bool) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	if withToken {
		req.Header.Set("X-API-Token", enginesTestToken)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestR845_EnginesAuth(t *testing.T) {
	h, _ := engineSurfaceR845(t)
	rec, _ := engineCallR845(t, h, http.MethodGet, "/api/train/engines", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("без токена: %d, ожидался 401", rec.Code)
	}
	rec, _ = engineCallR845(t, h, http.MethodGet, "/api/train/engines", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("с токеном: %d %s", rec.Code, rec.Body.String())
	}
}

func TestR845_EnginesList(t *testing.T) {
	h, _ := engineSurfaceR845(t)
	rec, out := engineCallR845(t, h, http.MethodGet, "/api/train/engines", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("список: %d %s", rec.Code, rec.Body.String())
	}
	if out["active"] != DefaultEngineID {
		t.Errorf("активный движок: %v", out["active"])
	}
	list, _ := out["engines"].([]any)
	if len(list) < 8 {
		t.Fatalf("движков %d, ожидалось минимум 8: %s", len(list), rec.Body.String())
	}
	ready, _ := out["ready"].(float64)
	if int(ready) != 2 {
		t.Errorf("готовых движков %v, ожидалось 2 (sft-qlora, merge-export)", out["ready"])
	}
	first, _ := list[0].(map[string]any)
	if first["id"] != DefaultEngineID || first["status"] != EngineReady {
		t.Errorf("первый в витрине: %v", first)
	}
	if first["teaches"] == "" || first["teaches"] == nil {
		t.Errorf("нет «чему учит» — витрина превратится в список id: %v", first)
	}
	// Активный движок помечен в самой карточке: странице не нужно сверять id с
	// отдельным полем корня.
	if first["active"] != true {
		t.Errorf("активный движок не помечен: %v", first)
	}
	second, _ := list[1].(map[string]any)
	if second["active"] != false {
		t.Errorf("неактивный движок помечен активным: %v", second)
	}
}

func TestR845_EngineCard(t *testing.T) {
	h, _ := engineSurfaceR845(t)
	rec, out := engineCallR845(t, h, http.MethodGet, "/api/train/engines/merge-export", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("карточка: %d %s", rec.Code, rec.Body.String())
	}
	engine, _ := out["engine"].(map[string]any)
	if engine["id"] != "merge-export" || engine["kind"] != "postprocess" {
		t.Errorf("карточка движка: %v", engine)
	}
	if out["active"] != false {
		t.Errorf("merge-export показан активным: %v", out["active"])
	}
	if rec, _ := engineCallR845(t, h, http.MethodGet, "/api/train/engines/nope", "", true); rec.Code != http.StatusNotFound {
		t.Errorf("неизвестный движок: %d", rec.Code)
	}
	if rec, _ := engineCallR845(t, h, http.MethodPost, "/api/train/engines", "{}", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST на список: %d", rec.Code)
	}
}

func TestR845_ValidateDryRun(t *testing.T) {
	h, _ := engineSurfaceR845(t)
	body := `{"engine":"merge-export","adapter":"job-a","dtype":"float32"}`
	rec, out := engineCallR845(t, h, http.MethodPost, "/api/train/engines/validate", body, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("validate: %d %s", rec.Code, rec.Body.String())
	}
	if out["ok"] != true {
		t.Fatalf("dry-run не прошёл: %s", rec.Body.String())
	}
	plan, _ := out["plan"].(map[string]any)
	argv, _ := plan["argv"].([]any)
	if len(argv) == 0 {
		t.Fatalf("в dry-run нет argv: %s", rec.Body.String())
	}
	joined := make([]string, 0, len(argv))
	for _, a := range argv {
		joined = append(joined, a.(string))
	}
	if !strings.Contains(strings.Join(joined, " "), "merge_lora.py") {
		t.Errorf("argv dry-run: %v", joined)
	}
	if out["status"] != EngineReady {
		t.Errorf("статус в dry-run: %v", out["status"])
	}

	// Планируемый движок: 200, ok=false, причина названа.
	rec, out = engineCallR845(t, h, http.MethodPost, "/api/train/engines/validate", `{"engine":"dpo"}`, true)
	if rec.Code != http.StatusOK || out["ok"] != false {
		t.Fatalf("dry-run планируемого: %d %s", rec.Code, rec.Body.String())
	}
	problems, _ := out["problems"].([]any)
	if len(problems) == 0 {
		t.Errorf("нет причины отказа: %s", rec.Body.String())
	}

	// Некорректный JSON — 400 до любой проверки.
	if rec, _ := engineCallR845(t, h, http.MethodPost, "/api/train/engines/validate", `{"engine":`, true); rec.Code != http.StatusBadRequest {
		t.Errorf("битый JSON: %d", rec.Code)
	}
	if rec, _ := engineCallR845(t, h, http.MethodGet, "/api/train/engines/validate", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET на validate: %d", rec.Code)
	}
}

// TestR845_FallbackToJobs — чужие пути поверхности движков не перехватываются:
// контракт заданий остаётся за genapi.
func TestR845_FallbackToJobs(t *testing.T) {
	h, _ := engineSurfaceR845(t)
	rec, _ := engineCallR845(t, h, http.MethodGet, "/api/train/jobs", "", true)
	if rec.Code != http.StatusTeapot {
		t.Fatalf("запрос ушёл не в fallback: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "fallback:/api/train/jobs") {
		t.Errorf("fallback не получил путь: %s", rec.Body.String())
	}
}
