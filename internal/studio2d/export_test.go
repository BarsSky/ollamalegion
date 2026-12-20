package studio2d

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func testExportProject() []byte {
	png := base64.StdEncoding.EncodeToString([]byte("PNGDATA"))
	wav := base64.StdEncoding.EncodeToString([]byte("RIFFWAVE"))
	return []byte(`{
		"format":"studio2d-project","version":1,
		"sheet":{"name":"walk","dataUrl":"data:image/png;base64,` + png + `","width":128,"height":64,"cols":2,"rows":1,"fps":8,"animation":"walk","mode":"loop"},
		"audio":{"eventName":"footstep","frame":0,"frames":[0,1],"volume":0.8,"dataUrl":"data:audio/wav;base64,` + wav + `"},
		"audio2":{"eventName":"impact","frame":1,"volume":0.5,"dataUrl":"data:audio/wav;base64,` + wav + `"}
	}`)
}

func TestBuildExportPack(t *testing.T) {
	path, size, err := BuildExportPack(testExportProject(), "p1", "godot", t.TempDir())
	if err != nil {
		t.Fatalf("BuildExportPack: %v", err)
	}
	if size <= 0 {
		t.Fatalf("size=%d", size)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	names := map[string]bool{}
	var manifest exportManifest
	for _, f := range zr.File {
		names[f.Name] = true
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open manifest: %v", err)
			}
			if err := json.NewDecoder(rc).Decode(&manifest); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
			rc.Close()
		}
	}
	for _, want := range []string{"sheet.png", "manifest.json", "audio/sound1.wav", "audio/sound2.wav", "project.studio2d.json"} {
		if !names[want] {
			t.Errorf("в пакете нет %s", want)
		}
	}
	if manifest.Engine != "godot" || manifest.Animation != "walk" || manifest.FPS != 8 {
		t.Fatalf("manifest=%+v", manifest)
	}
	if len(manifest.Frames) != 2 || manifest.Frames[1].X != 64 {
		t.Fatalf("frames=%+v", manifest.Frames)
	}
	if len(manifest.Sounds) != 2 || len(manifest.Events) != 3 {
		t.Fatalf("sounds/events=%d/%d", len(manifest.Sounds), len(manifest.Events))
	}
	if manifest.Events[0].Frame != 0 || manifest.Events[1].Frame != 1 || manifest.Events[2].Frame != 1 {
		t.Fatalf("events=%+v", manifest.Events)
	}
	// Исходный проект лежит рядом для повторной сборки.
	data, _ := os.ReadFile(path)
	if len(data) == 0 {
		t.Fatal("пустой пакет")
	}
}

func TestExportFactoryValidation(t *testing.T) {
	s := newTestStore(t, Options{})
	f := NewExportFactory(s, t.TempDir())
	if _, err := f(map[string]any{"format": "spritesheet", "engine": "generic"}); err == nil || !strings.Contains(err.Error(), "projectId") {
		t.Fatalf("без projectId err=%v", err)
	}
	if _, err := f(map[string]any{"projectId": "p_missing", "format": "spritesheet", "engine": "generic"}); err == nil {
		t.Fatal("несуществующий проект должен быть ошибкой")
	}
	if _, err := f(map[string]any{"projectId": "p_x", "format": "spritesheet", "engine": "nope"}); err == nil || !strings.Contains(err.Error(), "engine") {
		t.Fatalf("неизвестный engine err=%v", err)
	}
}
