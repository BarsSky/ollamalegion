//go:build llama_stub

// bridge_dockerfile_sources_test.go — R784 (2026-11-27): сторож «новый файл
// моста обязан попасть в COPY Dockerfile».
//
// ЖИВОЙ ДЕФЕКТ, ради которого сторож появился. В R784 в c/bridge добавились
// reasoning_budget.{h,c}, они попали в CMakeLists (BRIDGE_SOURCES), но НЕ в
// `COPY c/bridge/...` стадии bridge-builder. Полная пересборка образа шла ~50
// минут и упала на этапе generate: «Cannot find source file: reasoning_budget.c»
// / «No SOURCES given to target: ollamalegion_bridge». Та же ловушка уже была в
// R493 с prefix_cache.c — и тогда её лечили правкой Dockerfile без сторожа,
// поэтому она повторилась.
//
// ЧТО ПРОВЕРЯЕТСЯ.
//  1. Каждый файл из BRIDGE_SOURCES/BRIDGE_HEADERS существует на диске (опечатка
//     в CMakeLists = падение сборки в самом конце).
//  2. Каждый .c/.h из корня c/bridge перечислен в COPY-строке КАЖДОГО
//     Dockerfile, который копирует мост. Исключения — только служебные файлы
//     (CMakeLists.txt, README, tests/), они копируются отдельно или не нужны.
//
// Запуск: go test -tags llama_stub ./c/bridge -run TestR784
package bridge

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// dockerfilesWithBridge — Dockerfile'ы, которые копируют исходники моста.
var dockerfilesWithBridge = []string{
	"../../docker/cppworker/Dockerfile.gpu",
	"../../docker/cppworker/Dockerfile.cpu",
	"../../docker/cppworker/Dockerfile.r66",
}

// bridgeServiceFiles — файлы, которые НЕ обязаны быть в COPY: они либо не
// компилируются этой стадией, либо копируются отдельной строкой.
var bridgeServiceFiles = map[string]bool{
	"CMakeLists.txt": true,
	"README.md":      true,
	"bridge_stub.go": true,
	"bridge.go":      true,
}

// TestR784_CMakeSourcesExist — CMakeLists моста ссылается на существующие файлы.
func TestR784_CMakeSourcesExist(t *testing.T) {
	raw, err := os.ReadFile("CMakeLists.txt")
	if err != nil {
		t.Fatalf("чтение CMakeLists.txt: %v", err)
	}
	src := string(raw)
	missing := make([]string, 0)
	for _, name := range bridgeListedFiles(t, src) {
		if _, statErr := os.Stat(name); statErr != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("CMakeLists ссылается на отсутствующие файлы: %v", missing)
	}
}

// TestR784_DockerfileCopiesEveryBridgeSource — ни один .c/.h моста не забыт в COPY.
func TestR784_DockerfileCopiesEveryBridgeSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("чтение каталога моста: %v", err)
	}
	required := make([]string, 0)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || bridgeServiceFiles[name] {
			continue
		}
		if strings.HasSuffix(name, ".c") || strings.HasSuffix(name, ".h") {
			required = append(required, name)
		}
	}
	sort.Strings(required)
	if len(required) == 0 {
		t.Fatal("в каталоге моста не найдено ни одного .c/.h — сторож потерял точку отсчёта")
	}

	for _, df := range dockerfilesWithBridge {
		raw, readErr := os.ReadFile(filepath.Clean(df))
		if readErr != nil {
			t.Fatalf("чтение %s: %v", df, readErr)
		}
		copyLine := bridgeCopyLine(string(raw))
		if copyLine == "" {
			t.Fatalf("%s: не найдена строка `COPY c/bridge/...` — сторож потерял точку отсчёта", df)
		}
		for _, name := range required {
			if !strings.Contains(copyLine, "c/bridge/"+name) {
				t.Errorf("%s: в COPY не хватает c/bridge/%s — сборка образа упадёт на «Cannot find source file: %s»",
					df, name, name)
			}
		}
	}
}

// bridgeListedFiles — имена файлов из блоков set(BRIDGE_SOURCES ...) и
// set(BRIDGE_HEADERS ...).
func bridgeListedFiles(t *testing.T, src string) []string {
	t.Helper()
	re := regexp.MustCompile(`(?s)set\(BRIDGE_(?:SOURCES|HEADERS)(.*?)\)`)
	matches := re.FindAllStringSubmatch(src, -1)
	if len(matches) == 0 {
		t.Fatal("в CMakeLists не найдены BRIDGE_SOURCES/BRIDGE_HEADERS")
	}
	var out []string
	for _, m := range matches {
		for _, line := range strings.Split(m[1], "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			for _, field := range strings.Fields(line) {
				if strings.HasSuffix(field, ".c") || strings.HasSuffix(field, ".h") ||
					strings.HasSuffix(field, ".cpp") {
					out = append(out, field)
				}
			}
		}
	}
	return out
}

// bridgeCopyLine — строка COPY, которая копирует исходники моста в стадию сборки.
func bridgeCopyLine(src string) string {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "COPY ") && strings.Contains(trimmed, "c/bridge/bridge.h") {
			return trimmed
		}
	}
	return ""
}
