package balancer

// file_absent_fallback_r1120_test.go — R1120 (2026-12-25): Nemotron 404 после
// холодного выбора.
//
// ДИАГНОСТИЧЕСКИЙ АРХИВ ollamalegion-diag-1d4539fecb2a-20261225-072102.zip,
// балансер r1112, 07:18:56Z:
//   - «R493: свободный узел выбран под загрузку» → cppworker-gpu (файл есть);
//   - первая попытка слота не удалась, fallback selectByResourcesExcluding
//     выбрал HOST-RTX-1, где файла НЕТ;
//   - «ensureModelLoadedOnBackend: async load failed … model not found in ./models»
//     и клиент получил 404, хотя nodes_with_file=[cppworker-gpu, WIN-I9].
//
// ПРАВИЛО. Пока каталог хотя бы одного узла подтверждает файл, fallback-выбор
// НЕ отдаёт узел, о котором каталог достоверно знает, что файла там нет. Если
// каталог не опрошен/упал или файла нет нигде — прежнее поведение, без догадок.

import (
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// TestR1120_FallbackSkipsFileAbsentBackend — повторный выбор после занятого
// узла с файлом не должен уходить на свободный узел без файла.
func TestR1120_FallbackSkipsFileAbsentBackend(t *testing.T) {
	// file-node занят (1/1), no-file свободен и выгоднее по score.
	p := availProxyR493(t, map[string]int{"file-node": 1, "no-file": 4})
	p.config.Balancing.UseEnhancedScoring = false
	setMetricsR493(p, "file-node", nil, 20490)
	setMetricsR493(p, "no-file", nil, 20490)
	p.backends["file-node"].ActiveReqs = 1
	p.backends["no-file"].Backend.Weight = 100 // чтобы старый код точно выбрал no-file

	catalogStoreR552(p, "file-node", []string{"Nemotron-Labs-Cascade-3-30B-A3B-Q5_K_M.gguf"}, "")
	catalogStoreR552(p, "no-file", []string{"other-model.gguf"}, "")

	got, _ := p.tryAcquireAnyBackendSlotDetailed(
		"Nemotron-Labs-Cascade-3-30B-A3B-Q5_K_M", types.BackendTypeLlamaCpp)
	if got == "no-file" {
		t.Fatalf("fallback выбрал no-file, где каталог знает об отсутствии файла — " +
			"именно этот путь давал 404 «model not found in ./models» при файле на file-node")
	}
	if got != "" {
		t.Fatalf("ожидалось «слота нет, ждать» (\"\"), получен %q", got)
	}
}

// TestR1120_FallbackUnknownCatalogStillWorks — каталог not-file не опрошен:
// выбор не подменяется, иначе стенд без поллера перестал бы распределять.
func TestR1120_FallbackUnknownCatalogStillWorks(t *testing.T) {
	p := availProxyR493(t, map[string]int{"a": 1, "b": 4})
	p.config.Balancing.UseEnhancedScoring = false
	setMetricsR493(p, "a", nil, 20490)
	setMetricsR493(p, "b", nil, 20490)
	// Каталог известен только для одного узла и файла там нет; про второй
	// (b) каталог молчит — его нельзя исключать догадкой.
	catalogStoreR552(p, "a", []string{"other.gguf"}, "")

	// Проверяем именно fallback-селектор, без попытки загрузки через очередь.
	exclude := map[string]bool{"a": true}
	got := p.selectBackendExcluding("missing-model", exclude, types.BackendTypeLlamaCpp)
	if got != "b" {
		t.Fatalf("при неизвестном каталоге b обязан остаться кандидатом, получено %q", got)
	}
}

// TestR1120_FallbackFileAbsentEverywhereKeepsOldBehaviour — файла нет ни у кого
// (или каталог говорит это про всех, пока других данных нет): fallback не
// «придумывает» отсутствие кандидатов, а отдаёт обычный выбор.
func TestR1120_FallbackFileAbsentEverywhereKeepsOldBehaviour(t *testing.T) {
	p := availProxyR493(t, map[string]int{"a": 1, "b": 4})
	p.config.Balancing.UseEnhancedScoring = false
	setMetricsR493(p, "a", nil, 20490)
	setMetricsR493(p, "b", nil, 20490)
	catalogStoreR552(p, "a", []string{"other.gguf"}, "")
	catalogStoreR552(p, "b", []string{"other.gguf"}, "")

	exclude := map[string]bool{"a": true}
	if got := p.selectBackendExcluding("missing-model", exclude, types.BackendTypeLlamaCpp); got != "b" {
		t.Fatalf("файла нет нигде: старое поведение должно сохраниться, получено %q", got)
	}
}
