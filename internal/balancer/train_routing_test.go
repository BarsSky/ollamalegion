// train_routing_test.go — R853 (2026-12-04): маршрутизация запросов обучения.
//
// Покрывают обязательные утверждения интеграции:
//   - явные пути обучения дают тип trainer;
//   - текстовые, image- и media-пути НЕ классифицируются как trainer, а
//     /api/v1/train/* (ручка WebUI) не уходит в текстовый selectBackend;
//   - normalizeBackendType не превращает trainer в ollama (главная ловушка);
//   - порт тренажёра берётся из TrainerPort/дефолта, а не из OllamaPort;
//   - диспетчер для trainer отдаёт TrainRouter, в том числе в смешанном режиме;
//   - без здорового тренажёра TrainRouter отвечает 503 JSON, а не 404.
package balancer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestDetermineRequestBackendType_TrainerEndpoints(t *testing.T) {
	p := &Proxy{} // для путей обучения config не нужен: возврат раньше

	paths := []string{
		"/v1/train/jobs",
		"/v1/train/jobs/job-abc123",
		"/v1/train/capabilities",
		"/v1/train/artifacts/job-abc123/adapter.safetensors",
		"/api/train/jobs",
		"/api/train/capabilities",
	}
	for _, path := range paths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if got := p.determineRequestBackendType(req); got != types.BackendTypeTrainer {
			t.Errorf("path %s: got %q, want %q", path, got, types.BackendTypeTrainer)
		}
	}
}

func TestDetermineRequestBackendType_TrainerPathsAreNotTextImageOrMedia(t *testing.T) {
	p := &Proxy{}

	// Обратное направление: чужие пути не должны попасть в trainer.
	cases := map[string]types.BackendType{
		"/v1/chat/completions":   types.BackendTypeLlamaCpp,
		"/v1/images/generations": types.BackendTypeImage,
		"/v1/media/jobs":         types.BackendTypeMedia,
	}
	for path, want := range cases {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if got := p.determineRequestBackendType(req); got != want {
			t.Errorf("path %s: got %q, want %q", path, got, want)
		}
	}
}

func TestDetermineRequestBackendType_AdminTrainPathStaysManagement(t *testing.T) {
	// /api/v1/train/* — ручка API-сервера балансера (handlers_train.go), а НЕ
	// нативный контракт тренажёра. Она не должна классифицироваться как trainer:
	// иначе запрос ушёл бы в TrainRouter и потребовал бы зарегистрированный
	// бэкенд, хотя это просто прокси управляющей плоскости.
	p := &Proxy{config: &types.LoadBalancerConfig{
		Balancing: types.BalancingSettings{OperatingMode: "standard"},
	}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/train/capabilities", nil)
	got := p.determineRequestBackendType(req)
	if got == types.BackendTypeTrainer {
		t.Fatalf("/api/v1/train/capabilities ошибочно отнесён к trainer")
	}
	if isTrainEndpointPath("/api/v1/train/capabilities") {
		t.Fatal("isTrainEndpointPath не должен ловить /api/v1/train/*")
	}
}

func TestNormalizeBackendType_TrainerKept(t *testing.T) {
	if got := normalizeBackendType(types.BackendTypeTrainer); got != types.BackendTypeTrainer {
		t.Fatalf("normalizeBackendType(trainer) = %q, want trainer", got)
	}
	if got := normalizeBackendType(""); got != types.BackendTypeOllama {
		t.Fatalf("normalizeBackendType(\"\") = %q, want ollama", got)
	}
}

func TestGetBackendPort_Trainer(t *testing.T) {
	p := &Proxy{}
	withPort := &types.Backend{ID: "t1", Type: types.BackendTypeTrainer, TrainerPort: 19097}
	if got := p.getBackendPort(withPort); got != 19097 {
		t.Errorf("getBackendPort(trainer с TrainerPort) = %d, want 19097", got)
	}
	noPort := &types.Backend{ID: "t2", Type: types.BackendTypeTrainer}
	if got := p.getBackendPort(noPort); got != types.DefaultTrainerPort {
		t.Errorf("getBackendPort(trainer без порта) = %d, want %d", got, types.DefaultTrainerPort)
	}
}

func TestDefaultAllowedTypes_ExcludeTrainer(t *testing.T) {
	// Текстовый запрос не должен попадать на тренажёр: там нет ни модели, ни
	// /api/generate. Та же ловушка, что у image/media.
	p := &Proxy{config: &types.LoadBalancerConfig{
		Balancing: types.BalancingSettings{OperatingMode: "standard"},
	}}
	for _, bt := range p.getDefaultAllowedTypes() {
		if bt == types.BackendTypeTrainer {
			t.Fatalf("trainer попал в типы по умолчанию — текст может уйти в контроль-плоскость")
		}
	}
}

func TestBuildRoutersForDispatch_Trainer(t *testing.T) {
	p := &Proxy{}
	tr := NewTrainRouter(p)
	p.trainRouter = tr

	routers := p.buildRoutersForDispatch(types.BackendTypeTrainer)
	if len(routers) != 1 {
		t.Fatalf("routers = %d, want 1", len(routers))
	}
	if routers[0].BackendType() != types.BackendTypeTrainer {
		t.Fatalf("router type = %q, want trainer", routers[0].BackendType())
	}
	// Смешанный режим: без TrainerRouter путь обучения провалился бы в
	// текстовый flow (у image/media была та же ловушка).
	for _, r := range p.buildRoutersForDispatch("") {
		if r == nil {
			continue
		}
		if _, ok := r.(*TrainRouter); ok {
			return
		}
	}
	t.Fatal("в смешанном списке роутеров нет TrainRouter")
}

func TestTrainRouter_NoBackendReturns503(t *testing.T) {
	p := &Proxy{}
	tr := NewTrainRouter(p)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/train/capabilities", nil)
	if !tr.Route(rec, req) {
		t.Fatal("Route() = false для пути обучения — запрос провалится в текстовый flow")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код = %d, want 503", rec.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
			Hint string `json:"hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("тело не JSON: %v (%s)", err, rec.Body.String())
	}
	if body.Error.Code != "trainer_backend_unavailable" {
		t.Fatalf("code = %q, want trainer_backend_unavailable", body.Error.Code)
	}
	if body.Error.Hint == "" {
		t.Fatal("нет hint — оператор не знает, что поднять")
	}
}
