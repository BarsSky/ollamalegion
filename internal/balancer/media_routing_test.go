// media_routing_test.go — R-Media (2026-11-25): маршрутизация медиа-запросов.
//
// Покрывают обязательные утверждения интеграции:
//   - явные медиа-пути дают тип media_gen;
//   - текстовые и image-пути НЕ классифицируются как media;
//   - normalizeBackendType не превращает media_gen в ollama (главная ловушка);
//   - порт медиа-бэкенда берётся из MediaPort/дефолта, а не из OllamaPort;
//   - диспетчер для media_gen отдаёт MediaRouter.
package balancer

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func TestDetermineRequestBackendType_MediaEndpoints(t *testing.T) {
	p := &Proxy{} // для медиа-путей config не нужен: возврат происходит раньше

	paths := []string{
		"/v1/media/jobs",
		"/v1/media/jobs/job-abc123",
		"/v1/media/capabilities",
		"/v1/media/artifacts/job-abc123/output.wav",
		"/api/media/jobs",
		"/api/media/capabilities",
	}
	for _, path := range paths {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if got := p.determineRequestBackendType(req); got != types.BackendTypeMedia {
			t.Errorf("path %s: got %q, want %q", path, got, types.BackendTypeMedia)
		}
	}
}

func TestDetermineRequestBackendType_MediaPathsAreNotTextOrImage(t *testing.T) {
	p := &Proxy{}
	cases := map[string]types.BackendType{
		"/v1/chat/completions":  types.BackendTypeLlamaCpp,
		"/v1/images/generations": types.BackendTypeImage,
	}
	for path, want := range cases {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if got := p.determineRequestBackendType(req); got != want {
			t.Errorf("path %s: got %q, want %q", path, got, want)
		}
	}

	// И обратное: медиа-путь не должен уезжать в текстовый тип.
	req := httptest.NewRequest(http.MethodPost, "/v1/media/jobs", nil)
	if got := p.determineRequestBackendType(req); got == types.BackendTypeLlamaCpp {
		t.Fatalf("/v1/media/jobs классифицирован как llama.cpp — текстовый flow перехватит медиа")
	}
}

func TestNormalizeBackendType_MediaKept(t *testing.T) {
	// До R-Image ровно эта нормализация молча превращала image_cpp в ollama, и
	// image-бэкенд опрашивался как Ollama. Для media_gen цена та же.
	if got := normalizeBackendType(types.BackendTypeMedia); got != types.BackendTypeMedia {
		t.Fatalf("normalizeBackendType(media_gen) = %q, want media_gen", got)
	}
	if got := normalizeBackendType(""); got != types.BackendTypeOllama {
		t.Fatalf("normalizeBackendType(\"\") = %q, want ollama", got)
	}
}

func TestGetBackendPort_Media(t *testing.T) {
	p := &Proxy{}
	media := &types.Backend{ID: "m1", Type: types.BackendTypeMedia, MediaPort: 19096}
	if got := p.getBackendPort(media); got != 19096 {
		t.Errorf("getBackendPort(media с MediaPort) = %d, want 19096", got)
	}
	// Без явного порта — дефолт 18096, а не OllamaPort (0).
	noPort := &types.Backend{ID: "m2", Type: types.BackendTypeMedia}
	if got := p.getBackendPort(noPort); got != types.DefaultMediaWorkerPort {
		t.Errorf("getBackendPort(media без порта) = %d, want %d", got, types.DefaultMediaWorkerPort)
	}
}

func TestBuildRoutersForDispatch_Media(t *testing.T) {
	// buildRoutersForDispatch для media_gen возвращает ТОЛЬКО MediaRouter и не
	// трогает countBackendsByType (тот путь — для смешанного режима).
	p := &Proxy{}
	mr := NewMediaRouter(p)
	p.mediaRouter = mr

	routers := p.buildRoutersForDispatch(types.BackendTypeMedia)
	if len(routers) != 1 {
		t.Fatalf("routers = %d, want 1", len(routers))
	}
	if routers[0].BackendType() != types.BackendTypeMedia {
		t.Fatalf("router type = %q, want media_gen", routers[0].BackendType())
	}
	// Смешанный режим: медиа-роутер обязан быть в списке, иначе медиа-путь
	// провалится в текстовый flow (у image была та же ловушка).
	for _, r := range p.buildRoutersForDispatch("") {
		if r == nil {
			continue
		}
		if _, ok := r.(*MediaRouter); ok {
			return
		}
	}
	t.Fatal("в смешанном списке роутеров нет MediaRouter")
}
