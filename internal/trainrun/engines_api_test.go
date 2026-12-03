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
	"os"
	"path/filepath"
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
	if int(ready) != 8 {
		t.Errorf("готовых движков %v, ожидалось 8 (R851: в фикстуре все скрипты)", out["ready"])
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

// ============================================================
// R846: свои движки через API
// ============================================================

// engineSurfaceCustomR846 — поверхность со стендом своих движков.
func engineSurfaceCustomR846(t *testing.T) (http.Handler, *Registry, engineFixtureR845) {
	t.Helper()
	fx := newCustomFixtureR846(t)
	reg := NewRegistry(fx.settings)
	h := EngineRoutes(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}), reg, func(r *http.Request) bool {
		return r.Header.Get("X-API-Token") == enginesTestToken
	})
	return h, reg, fx
}

// writeCustomScriptR846 — скрипт рядом с engine.json (без него сохранение
// манифеста отказывает).
func writeCustomScriptR846(t *testing.T, fx engineFixtureR845, m EngineManifest) {
	t.Helper()
	if m.Requires.Script == "" {
		return
	}
	dir := filepath.Join(fx.settings.EnginesDir, m.ID)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, filepath.FromSlash(m.Requires.Script))), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(m.Requires.Script)), []byte("# stub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestR846_CustomSaveListDelete(t *testing.T) {
	h, reg, fx := engineSurfaceCustomR846(t)
	m := manifestR846("my-engine")
	writeCustomScriptR846(t, fx, m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	rec, out := engineCallR845(t, h, http.MethodPost, "/api/train/engines/custom", string(raw), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("сохранение своего движка: %d %s", rec.Code, rec.Body.String())
	}
	if out["manifestHash"] == "" || out["manifestHash"] == nil {
		t.Errorf("в ответе нет хеша манифеста: %s", rec.Body.String())
	}
	path := filepath.Join(fx.settings.EnginesDir, "my-engine", ManifestName)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("манифест не записан: %v", err)
	}

	// Список сразу видит движок (реестр перечитан без рестарта воркера).
	rec, out = engineCallR845(t, h, http.MethodGet, "/api/train/engines", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("список: %d", rec.Code)
	}
	found := false
	for _, item := range out["engines"].([]any) {
		e := item.(map[string]any)
		if e["id"] == "my-engine" {
			found = true
			if e["custom"] != true {
				t.Errorf("движок не помечен custom: %v", e)
			}
			if e["manifestHash"] == "" || e["manifestHash"] == nil {
				t.Errorf("в списке нет хеша манифеста: %v", e)
			}
		}
	}
	if !found {
		t.Fatalf("свой движок не появился в списке: %s", rec.Body.String())
	}

	// Карточка доступна как у любого движка.
	if rec, out = engineCallR845(t, h, http.MethodGet, "/api/train/engines/my-engine", "", true); rec.Code != http.StatusOK {
		t.Fatalf("карточка своего движка: %d %s", rec.Code, rec.Body.String())
	}

	// Удаление.
	if rec, _ = engineCallR845(t, h, http.MethodDelete, "/api/train/engines/custom/my-engine", "", true); rec.Code != http.StatusOK {
		t.Fatalf("удаление: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := reg.Get("my-engine"); ok {
		t.Error("движок остался в реестре после удаления")
	}
	if rec, _ = engineCallR845(t, h, http.MethodDelete, "/api/train/engines/custom/my-engine", "", true); rec.Code != http.StatusNotFound {
		t.Errorf("повторное удаление: %d", rec.Code)
	}
}

func TestR846_CustomSaveRejectsInvalid(t *testing.T) {
	h, _, _ := engineSurfaceCustomR846(t)
	// Нет title/teaches/command — манифест невалиден, на диск не попадает.
	body := `{"id":"bad-engine","version":1,"title":"","teaches":"","paths":{},"command":[],"artifacts":[]}`
	rec, out := engineCallR845(t, h, http.MethodPost, "/api/train/engines/custom", body, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("невалидный манифест принят: %d %s", rec.Code, rec.Body.String())
	}
	errObj, _ := out["error"].(map[string]any)
	if errObj["code"] != "manifest_invalid" {
		t.Errorf("код ошибки: %v", errObj)
	}
	if !strings.Contains(rec.Body.String(), "title") {
		t.Errorf("причина не названа: %s", rec.Body.String())
	}
	// Битый JSON — 400 bad_json.
	if rec, _ = engineCallR845(t, h, http.MethodPost, "/api/train/engines/custom", `{"id":`, true); rec.Code != http.StatusBadRequest {
		t.Errorf("битый JSON: %d", rec.Code)
	}
	// Не тот метод.
	if rec, _ = engineCallR845(t, h, http.MethodGet, "/api/train/engines/custom", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET на сохранение: %d", rec.Code)
	}
	if rec, _ = engineCallR845(t, h, http.MethodPost, "/api/train/engines/custom/x", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST на удаление: %d", rec.Code)
	}
}

// TestR846_CustomDryRun — dry-run своего движка через API: argv, предупреждение
// о неактивном движке и проверка пакетов (подменена: torch на хосте нет).
func TestR846_CustomDryRun(t *testing.T) {
	h, reg, fx := engineSurfaceCustomR846(t)
	m := manifestR846("my-engine")
	writeCustomScriptR846(t, fx, m)
	raw, _ := json.Marshal(m)
	if rec, _ := engineCallR845(t, h, http.MethodPost, "/api/train/engines/custom", string(raw), true); rec.Code != http.StatusOK {
		t.Fatalf("сохранение: %d", rec.Code)
	}
	body := `{"engine":"my-engine","dataset":"demo","base":"Qwen/Qwen3.5-4B","lr":0.0003}`
	rec, out := engineCallR845(t, h, http.MethodPost, "/api/train/engines/validate", body, true)
	if rec.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("dry-run своего движка: %d %s", rec.Code, rec.Body.String())
	}
	plan, _ := out["plan"].(map[string]any)
	argv, _ := plan["argv"].([]any)
	joined := make([]string, 0, len(argv))
	for _, a := range argv {
		joined = append(joined, a.(string))
	}
	if !strings.Contains(strings.Join(joined, " "), "train.py") {
		t.Errorf("argv dry-run: %v", joined)
	}
	// R847: движок выбран в теле задания, поэтому предупреждения «пойдёт
	// активным» быть не должно — это уже выбор, а не неявное поведение.
	if warnings, _ := out["warnings"].([]any); len(warnings) != 0 {
		t.Errorf("предупреждение о неактивном движке при явном выборе: %v", warnings)
	}
	// Движок виден в реестре как активный кандидат? Нет: активен встроенный.
	if reg.ActiveID() != DefaultEngineID {
		t.Errorf("активный движок изменился от сохранения: %q", reg.ActiveID())
	}
}
