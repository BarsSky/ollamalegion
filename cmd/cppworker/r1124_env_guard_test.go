package main

import (
	"os"
	"strings"
	"testing"
)

// R1124: модельные env-переключатели удалены. Guard не даёт вернуть их
// незаметно в основной код воркера (тесты и исторические комментарии не
// считаются).
func TestR1124_NoRemovedModelSpecificEnvReads(t *testing.T) {
	removed := []string{
		"CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE",
		"CPPWORKER_REASONING_ARCHS",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, env := range removed {
			if strings.Contains(src, `Getenv("`+env+`")`) {
				t.Errorf("%s снова читает удалённую модельную env %s", name, env)
			}
		}
	}
}
