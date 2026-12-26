//go:build llama_stub

// R1143: Dockerfile'ы копируют c/bridge по явному списку. Если новый заголовок
// (mtp_helper.h) не попал в этот список, CMake/CGO сборка падает уже на этапе
// bridge, хотя Go-тесты зелёные. Этот сторож требует наличие mtp_helper.h в
// каждом Dockerfile, который копирует bridge.h.
package cppbackend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestR1143_BridgeDockerfilesCopyMTPHelperHeader(t *testing.T) {
	dir := "../../docker/cppworker"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("не читается %s: %v", dir, err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "Dockerfile") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("не читается %s: %v", e.Name(), err)
		}
		text := string(raw)
		if !strings.Contains(text, "COPY c/bridge/bridge.h") {
			continue
		}
		checked++
		if !strings.Contains(text, "c/bridge/mtp_helper.h") {
			t.Errorf("%s: COPY bridge.h не содержит c/bridge/mtp_helper.h — bridge.c/CMake не найдут заголовок", e.Name())
		}
	}
	if checked == 0 {
		t.Fatal("не найдено Dockerfile с COPY c/bridge/bridge.h — проверка ничего не проверила")
	}
	t.Logf("проверено bridge Dockerfile'ов: %d", checked)
}
