package studio2d

import (
	_ "embed"
	"encoding/json"
)

// Unity-пак: JSON, который читает импортер OpenBone (MIT) и режет лист на
// спрайты + собирает AnimationClip на клип. Скрипт кладётся в Editor/.
//
//go:embed templates/OpenBoneSpriteSheetImporter.cs
var unityImporterCS []byte

type unitySheet struct {
	Generator     string           `json:"generator"`
	Version       int              `json:"version"`
	PixelsPerUnit float64          `json:"pixelsPerUnit"`
	Sheets        []unitySheetPage `json:"sheets"`
	Frames        []unityFrame     `json:"frames"`
	Clips         []unityClip      `json:"clips"`
}

type unitySheetPage struct {
	Image  string `json:"image"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type unityFrame struct {
	Name   string  `json:"name"`
	Sheet  int     `json:"sheet"`
	X      int     `json:"x"`
	Y      int     `json:"y"`
	Width  int     `json:"width"`
	Height int     `json:"height"`
	PivotX float64 `json:"pivotX"`
	PivotY float64 `json:"pivotY"`
	Alias  string  `json:"alias"`
}

type unityClip struct {
	Name   string   `json:"name"`
	FPS    int      `json:"fps"`
	Loop   bool     `json:"loop"`
	Frames []string `json:"frames"`
}

func unitySheetJSON(manifest exportManifest) ([]byte, error) {
	frames := make([]unityFrame, 0, len(manifest.Frames))
	names := make([]string, 0, len(manifest.Frames))
	for _, f := range manifest.Frames {
		name := f.Name
		if name == "" {
			name = "frame"
		}
		// Unity держит Y снизу; OpenBone importer ждёт bottom-up координаты.
		frames = append(frames, unityFrame{
			Name: name, Sheet: 0, X: f.X, Y: manifest.Sheet.Height - f.Y - f.Height,
			Width: f.Width, Height: f.Height, PivotX: 0.5, PivotY: 0.5,
		})
		names = append(names, name)
	}
	animation := manifest.Animation
	if animation == "" {
		animation = "play"
	}
	loop := manifest.Mode == "loop" || manifest.Mode == "pingPong" || manifest.Mode == ""
	doc := unitySheet{
		Generator: "OpenBone", Version: 1, PixelsPerUnit: 100,
		Sheets: []unitySheetPage{{Image: "sheet." + manifest.Sheet.Format, Width: manifest.Sheet.Width, Height: manifest.Sheet.Height}},
		Frames: frames,
		Clips:  []unityClip{{Name: animation, FPS: manifest.FPS, Loop: loop, Frames: names}},
	}
	return json.MarshalIndent(doc, "", "  ")
}
