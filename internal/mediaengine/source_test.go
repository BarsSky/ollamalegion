package mediaengine

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"ollama-loadbalancer/internal/genapi"
)

// catalogWithSource — каталог с одним настоящим (http_json) движком, у модели
// которого объявлен источник весов.
func catalogWithSource(source *ModelSource) *Catalog {
	return &Catalog{
		Version: 1,
		Engines: []EngineSpec{
			{
				ID:         "ace-step-1.5",
				Kind:       KindAudio,
				Protocol:   ProtocolHTTPJSON,
				Endpoint:   "http://127.0.0.1:18098",
				TimeoutSec: 60,
				Models: []ModelSpec{
					{
						ID:             "acestep-v15-turbo",
						VRAMEstimateMB: 6500,
						Formats:        []string{"wav"},
						Default:        true,
						Source:         source,
					},
				},
			},
		},
	}
}

// readyState — «веса на месте»: гейт не мешает.
func readyState(string, ModelSpec) InstallState { return InstallState{Ready: true} }

func TestCatalogSourceValidation(t *testing.T) {
	good := &ModelSource{Repo: "ACE-Music/Ace-Step1.5", Files: []string{"vae", "config.json"}}
	if err := catalogWithSource(good).Validate(); err != nil {
		t.Fatalf("корректный источник не прошёл проверку: %v", err)
	}

	cases := []struct {
		name   string
		source *ModelSource
		want   string
	}{
		{"repo без owner", &ModelSource{Repo: "Ace-Step1.5"}, "source"},
		{"абсолютный шаблон", &ModelSource{Repo: "a/b", Files: []string{"/etc/passwd"}}, "абсолютный путь"},
		{"выход из корня", &ModelSource{Repo: "a/b", Files: []string{"../x"}}, "выходит за корень"},
		{"ревизия с сегментом", &ModelSource{Repo: "a/b", Revision: "feature/x"}, "ревизия"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := catalogWithSource(c.source).Validate()
			if err == nil {
				t.Fatalf("невалидный источник принят")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("ошибка не объясняет причину (%q): %v", c.want, err)
			}
		})
	}

	// Синтетика не может иметь источника: веса ей не нужны, и запись
	// «mock-tone из репозитория X» была бы ложью в capabilities.
	mock := catalogWithSource(&ModelSource{Repo: "a/b"})
	mock.Engines[0].Protocol = ProtocolBuiltinMock
	if err := mock.Validate(); err == nil || !strings.Contains(err.Error(), "синтетики") {
		t.Errorf("источник у синтетики не отвергнут: %v", err)
	}
}

func TestRegistryFindModel(t *testing.T) {
	reg, err := NewRegistry(catalogWithSource(&ModelSource{Repo: "ACE-Music/Ace-Step1.5"}), Options{})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	if e, m, ok := reg.FindModel("ace-step-1.5/acestep-v15-turbo"); !ok || e.ID() != "ace-step-1.5" || m.ID != "acestep-v15-turbo" {
		t.Errorf("ссылка engine/model не найдена: %v %v %v", e, m, ok)
	}
	if _, m, ok := reg.FindModel("acestep-v15-turbo"); !ok || m.ID != "acestep-v15-turbo" {
		t.Errorf("голый id модели не найден: %v", ok)
	}
	if _, _, ok := reg.FindModel("нет/такой"); ok {
		t.Errorf("неизвестная ссылка признана найденной")
	}
	if _, _, ok := reg.FindModel(""); ok {
		t.Errorf("пустая ссылка признана найденной")
	}
}

// TestFactoryGate_RefusesWhenWeightsMissing — «весов нет» обязан быть отказом
// с 503 и списком файлов, а не 400 и не 202.
func TestFactoryGate_RefusesWhenWeightsMissing(t *testing.T) {
	var asked struct {
		engine string
		model  string
	}
	reg, err := NewRegistry(catalogWithSource(&ModelSource{Repo: "ACE-Music/Ace-Step1.5"}), Options{
		ModelStatus: func(engineID string, m ModelSpec) InstallState {
			asked.engine, asked.model = engineID, m.ID
			return InstallState{
				Ready:          false,
				Reason:         "модель не установлена",
				Missing:        []string{"vae/diffusion_pytorch_model.safetensors"},
				Dir:            "/data/media-hf/ACE-Music/Ace-Step1.5/main",
				TotalBytes:     10 << 30,
				InstalledBytes: 0,
			}
		},
	})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}

	_, err = reg.Factory()(map[string]any{"format": "wav", "prompt": "lo-fi"})
	var refused *genapi.RefuseError
	if !errors.As(err, &refused) {
		t.Fatalf("ожидался отказ гейта, получено %v", err)
	}
	if refused.Status != http.StatusServiceUnavailable {
		t.Errorf("HTTP-код отказа %d, ожидался 503", refused.Status)
	}
	if refused.Code != "model_not_installed" {
		t.Errorf("код отказа %q", refused.Code)
	}
	if !strings.Contains(refused.Message, "ace-step-1.5/acestep-v15-turbo") {
		t.Errorf("отказ не называет модель: %q", refused.Message)
	}
	if !strings.Contains(refused.Hint, "/api/media/hf/pull") {
		t.Errorf("подсказка не ведёт к загрузке: %q", refused.Hint)
	}
	missing, ok := refused.Fields["missing"].([]string)
	if !ok || len(missing) != 1 {
		t.Errorf("список отсутствующих файлов потерялся: %+v", refused.Fields)
	}
	if refused.Fields["dir"] != "/data/media-hf/ACE-Music/Ace-Step1.5/main" {
		t.Errorf("каталог установки в отказе: %+v", refused.Fields["dir"])
	}
	// Гейт спрашивает про ТУ модель, которая выбрана, и не подменяет движок.
	if asked.engine != "ace-step-1.5" || asked.model != "acestep-v15-turbo" {
		t.Errorf("гейт спросил не про ту модель: %+v", asked)
	}
}

func TestFactoryGate_PassesWhenWeightsPresent(t *testing.T) {
	reg, err := NewRegistry(catalogWithSource(&ModelSource{Repo: "ACE-Music/Ace-Step1.5"}), Options{
		ModelStatus: readyState,
	})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	body := map[string]any{"format": "wav", "prompt": "lo-fi"}
	spec, err := reg.Factory()(body)
	if err != nil {
		t.Fatalf("гейт отказал при готовых весах: %v", err)
	}
	if spec.Work == nil || spec.Kind != "media" {
		t.Errorf("задание не собрано: %+v", spec)
	}
	// Разрешённая связка пишется в тело — по ней живёт карточка задания.
	if body["model"] != "ace-step-1.5/acestep-v15-turbo" || body["engine"] != "ace-step-1.5" {
		t.Errorf("тело задания не обновлено: %v", body)
	}
}

// TestFactoryGate_SkippedWithoutSource — модель без источника (веса в образе
// движка) гейтом не проверяется вовсе: каталог про неё ничего не знает.
func TestFactoryGate_SkippedWithoutSource(t *testing.T) {
	called := false
	cat := catalogWithSource(nil)
	reg, err := NewRegistry(cat, Options{
		ModelStatus: func(string, ModelSpec) InstallState {
			called = true
			return InstallState{Ready: false, Reason: "не установлено"}
		},
	})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	body := map[string]any{"format": "wav", "prompt": "lo-fi"}
	if _, err := reg.Factory()(body); err != nil {
		t.Fatalf("модель без источника отвергнута: %v", err)
	}
	if called {
		t.Errorf("гейт спрашивал про модель без источника")
	}
}

// TestFactoryGate_NilHookMeansNoGate — каталог без загрузок (mkdir-less стенд,
// тесты) работает как раньше: nil-хук не гейт, а не «всегда отказ».
func TestFactoryGate_NilHookMeansNoGate(t *testing.T) {
	reg, err := NewRegistry(catalogWithSource(&ModelSource{Repo: "a/b"}), Options{})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	if _, err := reg.Factory()(map[string]any{"format": "wav", "prompt": "x"}); err != nil {
		t.Fatalf("без хука модель отвергнута: %v", err)
	}
}

func TestCapabilities_IncludesSource(t *testing.T) {
	src := &ModelSource{Repo: "ACE-Music/Ace-Step1.5", Revision: "main", Files: []string{"vae"}}
	reg, err := NewRegistry(catalogWithSource(src), Options{})
	if err != nil {
		t.Fatalf("реестр: %v", err)
	}
	caps := reg.Capabilities()
	engines, ok := caps["engines"].([]map[string]any)
	if !ok || len(engines) != 1 {
		t.Fatalf("движки в capabilities: %+v", caps["engines"])
	}
	models, ok := engines[0]["models"].([]map[string]any)
	if !ok || len(models) != 1 {
		t.Fatalf("модели в capabilities: %+v", engines[0]["models"])
	}
	source, ok := models[0]["source"].(map[string]any)
	if !ok {
		t.Fatalf("источник не попал в capabilities: %+v", models[0])
	}
	if source["repo"] != "ACE-Music/Ace-Step1.5" || source["revision"] != "main" {
		t.Errorf("источник в capabilities неверен: %+v", source)
	}
	if source["key"] != "ACE-Music/Ace-Step1.5@main" {
		t.Errorf("ключ источника %v", source["key"])
	}
}

// TestShippedCatalogSourcesMatchLoader — источники в поставляемом каталоге
// обязаны проходить проверку загрузчика (hfpull), иначе воркер откажет на
// старте уже в образе.
func TestShippedCatalogSourcesMatchLoader(t *testing.T) {
	cat, err := LoadCatalog("../../config/media-engine-catalog.json")
	if err != nil {
		t.Fatalf("поставляемый каталог: %v", err)
	}
	withSource := 0
	for _, e := range cat.Engines {
		for _, m := range e.Models {
			if m.Source == nil {
				continue
			}
			withSource++
			norm, err := m.Source.HFSource(e.ID + "/" + m.ID).Normalized()
			if err != nil {
				t.Errorf("%s/%s: источник невалиден: %v", e.ID, m.ID, err)
				continue
			}
			if norm.Revision == "" {
				t.Errorf("%s/%s: ревизия не нормализована", e.ID, m.ID)
			}
			if len(norm.Files) == 0 {
				// Пустой список = «качать весь репозиторий». Для движков,
				// объявленных в каталоге, это осознанное решение: оно должно
				// быть видно, а не подразумеваться.
				t.Logf("%s/%s: источник качает репозиторий целиком", e.ID, m.ID)
			}
			// Источник должен быть настоящим: у моделей, объявленных в
			// каталоге как реальные движки, репозиторий — конкретный owner/name.
			if !strings.Contains(m.Source.Repo, "/") {
				t.Errorf("%s/%s: repo %q", e.ID, m.ID, m.Source.Repo)
			}
		}
	}
	if withSource == 0 {
		t.Fatalf("в поставляемом каталоге нет ни одного источника весов")
	}
}
