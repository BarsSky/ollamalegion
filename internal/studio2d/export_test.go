package studio2d

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"io"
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
	contents := map[string]string{}
	var manifest exportManifest
	for _, f := range zr.File {
		names[f.Name] = true
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		if f.Name == "manifest.json" {
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
		}
		if f.Name == "walk.tres" || f.Name == "walk.tscn" {
			contents[f.Name] = string(data)
		}
	}
	for _, want := range []string{"sheet.png", "manifest.json", "audio/sound1.wav", "audio/sound2.wav", "project.studio2d.json", "walk.tres", "walk.tscn"} {
		if !names[want] {
			t.Errorf("в пакете нет %s", want)
		}
	}
	if !strings.Contains(contents["walk.tres"], `[gd_resource type="SpriteFrames"`) ||
		!strings.Contains(contents["walk.tres"], "region = Rect2(64, 0, 64, 64)") ||
		!strings.Contains(contents["walk.tres"], `"name": &"walk"`) {
		t.Fatalf("godot .tres некорректен: %s", contents["walk.tres"])
	}
	if !strings.Contains(contents["walk.tscn"], `type="AnimatedSprite2D"`) ||
		!strings.Contains(contents["walk.tscn"], `animation = &"walk"`) {
		t.Fatalf("godot .tscn некорректен: %s", contents["walk.tscn"])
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

func TestBuildExportPackUnity(t *testing.T) {
	path, _, err := BuildExportPack(testExportProject(), "p1", "unity", t.TempDir())
	if err != nil {
		t.Fatalf("BuildExportPack unity: %v", err)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	var sheet unitySheet
	foundJSON, foundImporter := false, false
	for _, f := range zr.File {
		switch f.Name {
		case "walk.unity.json":
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open unity json: %v", err)
			}
			if err := json.NewDecoder(rc).Decode(&sheet); err != nil {
				rc.Close()
				t.Fatalf("decode unity json: %v", err)
			}
			rc.Close()
			foundJSON = true
		case "Editor/OpenBoneSpriteSheetImporter.cs":
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open importer: %v", err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatalf("read importer: %v", err)
			}
			if !strings.Contains(string(data), "OpenBoneSpriteSheetImporter") {
				t.Fatalf("импортер без класса")
			}
			foundImporter = true
		}
	}
	if !foundJSON || !foundImporter {
		t.Fatalf("unity json=%v importer=%v", foundJSON, foundImporter)
	}
	if len(sheet.Frames) != 2 || len(sheet.Clips) != 1 || sheet.Clips[0].Name != "walk" {
		t.Fatalf("unity sheet=%+v", sheet)
	}
	if sheet.Frames[0].Y != 0 || sheet.Frames[1].X != 64 {
		t.Fatalf("unity frames=%+v", sheet.Frames)
	}
	if sheet.Sheets[0].Image != "sheet.png" || sheet.Generator != "OpenBone" {
		t.Fatalf("unity sheet meta=%+v", sheet.Sheets)
	}
}

func TestBuildExportPackFlutter(t *testing.T) {
	path, _, err := BuildExportPack(testExportProject(), "p1", "flutter", t.TempDir())
	if err != nil {
		t.Fatalf("BuildExportPack flutter: %v", err)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	var atlas tpAtlas
	foundAtlas, foundSheet, foundFlame := false, false, false
	for _, f := range zr.File {
		switch f.Name {
		case "walk.json":
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open atlas: %v", err)
			}
			if err := json.NewDecoder(rc).Decode(&atlas); err != nil {
				rc.Close()
				t.Fatalf("decode atlas: %v", err)
			}
			rc.Close()
			foundAtlas = true
		case "lib/openbone_sprite_sheet.dart", "lib/openbone_flame.dart":
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open %s: %v", f.Name, err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatalf("read %s: %v", f.Name, err)
			}
			if f.Name == "lib/openbone_sprite_sheet.dart" {
				foundSheet = strings.Contains(string(data), "class OpenBoneSpriteSheet")
			} else {
				foundFlame = strings.Contains(string(data), "class OpenBoneSpriteComponent")
			}
		}
	}
	if !foundAtlas || !foundSheet || !foundFlame {
		t.Fatalf("atlas=%v sheet=%v flame=%v", foundAtlas, foundSheet, foundFlame)
	}
	if _, ok := atlas.Frames["frame0"]; !ok || len(atlas.Frames) != 2 {
		t.Fatalf("atlas frames=%+v", atlas.Frames)
	}
	if len(atlas.Animations["walk"]) != 2 || atlas.Meta.Image != "sheet.png" {
		t.Fatalf("atlas=%+v", atlas)
	}
	if len(atlas.Meta.OpenBone.Clips) != 1 || !atlas.Meta.OpenBone.Clips[0].Loop {
		t.Fatalf("clips=%+v", atlas.Meta.OpenBone.Clips)
	}
}

func TestBuildExportPackGeneric(t *testing.T) {
	path, _, err := BuildExportPack(testExportProject(), "p1", "generic", t.TempDir())
	if err != nil {
		t.Fatalf("BuildExportPack generic: %v", err)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	var arrayAtlas tpArrayAtlas
	foundHash, foundArray := false, false
	for _, f := range zr.File {
		switch f.Name {
		case "walk.json":
			foundHash = true
		case "walk.array.json":
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open array atlas: %v", err)
			}
			if err := json.NewDecoder(rc).Decode(&arrayAtlas); err != nil {
				rc.Close()
				t.Fatalf("decode array atlas: %v", err)
			}
			rc.Close()
			foundArray = true
		}
	}
	if !foundHash || !foundArray {
		t.Fatalf("hash=%v array=%v", foundHash, foundArray)
	}
	if len(arrayAtlas.Frames) != 2 || arrayAtlas.Frames[1].Filename != "frame1" ||
		arrayAtlas.Frames[1].Frame.X != 64 || len(arrayAtlas.Animations["walk"]) != 2 {
		t.Fatalf("array atlas=%+v", arrayAtlas)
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
