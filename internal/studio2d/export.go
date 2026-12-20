package studio2d

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
)

// R1016 (2026-12-20): экспортный срез 2D-студии. Пока это универсальный
// спрайт-пак (sheet + manifest + звуки), пригодный как основа для
// Unity/Godot/Flutter/generic; нативная упаковка через @openbone/cli — следующий
// шаг. Формат остаётся одним: .obonb/.obone — мастер-файл, движковый пак — производный.

var exportEngines = map[string]bool{
	"generic": true, "godot": true, "unity": true, "flutter": true,
}

type exportProject struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	Sheet   struct {
		Name      string `json:"name"`
		DataURL   string `json:"dataUrl"`
		Animation string `json:"animation"`
		Mode      string `json:"mode"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
		Cols      int    `json:"cols"`
		Rows      int    `json:"rows"`
		FPS       int    `json:"fps"`
		Frames    []struct {
			Name string `json:"name"`
			Rect struct {
				X      int `json:"x"`
				Y      int `json:"y"`
				Width  int `json:"width"`
				Height int `json:"height"`
			} `json:"rect"`
		} `json:"frames"`
	} `json:"sheet"`
	Audio  *exportAudio `json:"audio"`
	Audio2 *exportAudio `json:"audio2"`
}

type exportAudio struct {
	EventName string  `json:"eventName"`
	Frame     int     `json:"frame"`
	Frames    []int   `json:"frames"`
	Volume    float64 `json:"volume"`
	DataURL   string  `json:"dataUrl"`
	FileName  string  `json:"fileName"`
}

type exportFrame struct {
	Name   string `json:"name,omitempty"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type exportEvent struct {
	Name   string  `json:"name"`
	Frame  int     `json:"frame"`
	Volume float64 `json:"volume"`
	Sound  string  `json:"sound"`
}

type exportSound struct {
	Name string `json:"name"`
	File string `json:"file"`
}

type exportSheetMeta struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Format string `json:"format"`
}

type exportManifest struct {
	Format    string          `json:"format"`
	Version   int             `json:"version"`
	Engine    string          `json:"engine"`
	ProjectID string          `json:"projectId"`
	Animation string          `json:"animation"`
	FPS       int             `json:"fps"`
	Mode      string          `json:"mode"`
	Sheet     exportSheetMeta `json:"sheet"`
	Frames    []exportFrame   `json:"frames"`
	Events    []exportEvent   `json:"events"`
	Sounds    []exportSound   `json:"sounds"`
	Notes     string          `json:"notes,omitempty"`
}

// ExportArtifactsDir — куда складывать zip-пакеты (внутри data-dir).
func ExportArtifactsDir(dataDir string) string {
	return filepath.Join(dataDir, "exports")
}

// NewExportFactory — фабрика экспортных заданий для genapi/studio2dworker.
func NewExportFactory(store *Store, artifactsDir string) genapi.Factory {
	return func(body map[string]any) (genapi.Spec, error) {
		projectID := stringParam(body["projectId"])
		if projectID == "" {
			return genapi.Spec{}, fmt.Errorf("projectId обязателен")
		}
		format := stringParam(body["format"])
		if format == "" {
			format = "spritesheet"
		}
		if format != "spritesheet" {
			return genapi.Spec{}, fmt.Errorf("неизвестный format %q (доступно: spritesheet)", format)
		}
		engine := stringParam(body["engine"])
		if engine == "" {
			engine = "generic"
		}
		engine = strings.ToLower(engine)
		if !exportEngines[engine] {
			return genapi.Spec{}, fmt.Errorf("неизвестный engine %q (доступно: generic, godot, unity, flutter)", engine)
		}
		if _, err := store.Get(projectID); err != nil {
			return genapi.Spec{}, fmt.Errorf("проект %q не найден", projectID)
		}
		return genapi.Spec{
			Kind: "studio2d-export",
			Work: func(job *genjob.Job) genapi.Work {
				return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					rec, err := store.Get(projectID)
					if err != nil {
						return nil, err
					}
					p.Set(20, "сборка спрайт-пака")
					dir := filepath.Join(artifactsDir, p.ID())
					packPath, packSize, err := BuildExportPack(rec.Project, rec.ID, engine, dir)
					if err != nil {
						return nil, err
					}
					p.Set(90, "пакет готов")
					return []genjob.Artifact{{
						Name: "studio2d-export.zip", Format: "zip", Size: packSize, Path: packPath,
					}}, nil
				}
			},
		}, nil
	}
}

func stringParam(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case json.Number:
		return strings.TrimSpace(t.String())
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

// BuildExportPack собирает zip: sheet + manifest.json + audio/* + исходный
// проект. Возвращает путь к zip и его размер.
func BuildExportPack(project []byte, projectID, engine, outDir string) (string, int64, error) {
	if engine == "" {
		engine = "generic"
	}
	if !exportEngines[engine] {
		return "", 0, fmt.Errorf("неизвестный engine %q", engine)
	}
	var p exportProject
	if err := json.Unmarshal(project, &p); err != nil {
		return "", 0, fmt.Errorf("некорректный проект: %w", err)
	}
	if p.Format != ProjectFormat || p.Version != ProjectVersion {
		return "", 0, fmt.Errorf("некорректный формат проекта")
	}
	if strings.TrimSpace(p.Sheet.DataURL) == "" || p.Sheet.Width <= 0 || p.Sheet.Height <= 0 {
		return "", 0, fmt.Errorf("в проекте нет листа")
	}
	sheetBytes, sheetExt, err := decodeDataURL(p.Sheet.DataURL)
	if err != nil {
		return "", 0, fmt.Errorf("лист: %w", err)
	}
	frames := exportFrames(p)
	if len(frames) == 0 {
		return "", 0, fmt.Errorf("в проекте нет кадров")
	}
	manifest := exportManifest{
		Format: "studio2d-export", Version: 1, Engine: engine, ProjectID: projectID,
		Animation: p.Sheet.Animation, FPS: p.Sheet.FPS, Mode: p.Sheet.Mode,
		Sheet:  exportSheetMeta{Width: p.Sheet.Width, Height: p.Sheet.Height, Format: sheetExt},
		Frames: frames,
		Notes:  "Универсальный спрайт-пак studio2d; .obone/.obonb остаётся мастер-файлом.",
	}
	type exportFile struct {
		name string
		data []byte
	}
	files := make([]exportFile, 0, 8)
	files = append(files, exportFile{name: "sheet." + sheetExt, data: sheetBytes})
	addAudio := func(a *exportAudio, fallbackName string) error {
		if a == nil || strings.TrimSpace(a.DataURL) == "" {
			return nil
		}
		data, ext, err := decodeDataURL(a.DataURL)
		if err != nil {
			return fmt.Errorf("%s: %w", fallbackName, err)
		}
		name := strings.TrimSpace(a.EventName)
		if name == "" {
			name = fallbackName
		}
		soundFile := "audio/" + fallbackName + "." + ext
		files = append(files, exportFile{name: soundFile, data: data})
		manifest.Sounds = append(manifest.Sounds, exportSound{Name: name, File: soundFile})
		eventFrames := a.Frames
		if len(eventFrames) == 0 {
			eventFrames = []int{a.Frame}
		}
		for _, frame := range eventFrames {
			manifest.Events = append(manifest.Events, exportEvent{
				Name: a.EventName, Frame: frame, Volume: a.Volume, Sound: name,
			})
		}
		return nil
	}
	if err := addAudio(p.Audio, "sound1"); err != nil {
		return "", 0, err
	}
	if err := addAudio(p.Audio2, "sound2"); err != nil {
		return "", 0, err
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", 0, err
	}
	files = append(files,
		exportFile{name: "manifest.json", data: manifestJSON},
		exportFile{name: "project.studio2d.json", data: project},
	)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", 0, err
	}
	packPath := filepath.Join(outDir, "studio2d-export.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			return "", 0, err
		}
		if _, err := w.Write(f.data); err != nil {
			return "", 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return "", 0, err
	}
	if err := writeAtomic(packPath, buf.Bytes()); err != nil {
		return "", 0, err
	}
	return packPath, int64(buf.Len()), nil
}

func exportFrames(p exportProject) []exportFrame {
	if len(p.Sheet.Frames) > 0 {
		out := make([]exportFrame, 0, len(p.Sheet.Frames))
		for i, f := range p.Sheet.Frames {
			name := f.Name
			if name == "" {
				name = "frame" + strconv.Itoa(i)
			}
			out = append(out, exportFrame{
				Name: name, X: f.Rect.X, Y: f.Rect.Y, Width: f.Rect.Width, Height: f.Rect.Height,
			})
		}
		return out
	}
	cols, rows := p.Sheet.Cols, p.Sheet.Rows
	if cols <= 0 {
		cols = 1
	}
	if rows <= 0 {
		rows = 1
	}
	fw := p.Sheet.Width / cols
	fh := p.Sheet.Height / rows
	if fw <= 0 || fh <= 0 {
		return nil
	}
	out := make([]exportFrame, 0, cols*rows)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			out = append(out, exportFrame{
				Name: "frame" + strconv.Itoa(r*cols+c),
				X:    c * fw, Y: r * fh, Width: fw, Height: fh,
			})
		}
	}
	return out
}

func decodeDataURL(s string) ([]byte, string, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "data:") {
		return nil, "", fmt.Errorf("ожидался data URL")
	}
	comma := strings.IndexByte(s, ',')
	if comma < 0 {
		return nil, "", fmt.Errorf("data URL без запятой")
	}
	header := s[len("data:"):comma]
	payload := s[comma+1:]
	if !strings.Contains(header, ";base64") {
		return nil, "", fmt.Errorf("поддерживается только base64 data URL")
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, "", err
	}
	mime := strings.TrimSuffix(strings.Split(header, ";")[0], ";base64")
	ext := "bin"
	switch mime {
	case "image/png":
		ext = "png"
	case "image/jpeg":
		ext = "jpg"
	case "image/webp":
		ext = "webp"
	case "audio/wav", "audio/x-wav":
		ext = "wav"
	case "audio/mpeg":
		ext = "mp3"
	case "audio/ogg":
		ext = "ogg"
	}
	return data, ext, nil
}
