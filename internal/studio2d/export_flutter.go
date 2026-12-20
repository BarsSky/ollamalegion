package studio2d

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed templates/openbone_sprite_sheet.dart
var flutterSheetDart []byte

//go:embed templates/openbone_flame.dart
var flutterFlameDart []byte

type tpRect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

type tpSize struct {
	W int `json:"w"`
	H int `json:"h"`
}

type tpPivot struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type tpFrame struct {
	Frame            tpRect  `json:"frame"`
	Rotated          bool    `json:"rotated"`
	Trimmed          bool    `json:"trimmed"`
	SpriteSourceSize tpRect  `json:"spriteSourceSize"`
	SourceSize       tpSize  `json:"sourceSize"`
	Pivot            tpPivot `json:"pivot"`
}

type tpClipMeta struct {
	Name   string `json:"name"`
	FPS    int    `json:"fps"`
	Loop   bool   `json:"loop"`
	Frames int    `json:"frames"`
}

type tpOpenBoneMeta struct {
	Clips      []tpClipMeta `json:"clips"`
	Origin     tpPivot      `json:"origin"`
	SourceSize tpSize       `json:"sourceSize"`
}

type tpMeta struct {
	App      string         `json:"app"`
	URL      string         `json:"url"`
	Version  string         `json:"version"`
	Image    string         `json:"image"`
	Format   string         `json:"format"`
	Size     tpSize         `json:"size"`
	Scale    string         `json:"scale"`
	OpenBone tpOpenBoneMeta `json:"openbone"`
}

type tpAtlas struct {
	Frames     map[string]tpFrame  `json:"frames"`
	Animations map[string][]string `json:"animations"`
	Meta       tpMeta              `json:"meta"`
}

type tpArrayFrame struct {
	Filename string `json:"filename"`
	tpFrame
}

type tpArrayAtlas struct {
	Frames     []tpArrayFrame      `json:"frames"`
	Animations map[string][]string `json:"animations"`
	Meta       tpMeta              `json:"meta"`
}

func atlasFrameData(manifest exportManifest) (map[string]tpFrame, []string) {
	framesMap := make(map[string]tpFrame, len(manifest.Frames))
	names := make([]string, 0, len(manifest.Frames))
	seen := make(map[string]bool, len(manifest.Frames))
	for i, f := range manifest.Frames {
		name := f.Name
		if name == "" {
			name = fmt.Sprintf("frame%d", i)
		}
		if seen[name] {
			name = fmt.Sprintf("%s_%d", name, i)
		}
		seen[name] = true
		names = append(names, name)
		framesMap[name] = tpFrame{
			Frame:            tpRect{X: f.X, Y: f.Y, W: f.Width, H: f.Height},
			SpriteSourceSize: tpRect{X: 0, Y: 0, W: f.Width, H: f.Height},
			SourceSize:       tpSize{W: f.Width, H: f.Height},
			Pivot:            tpPivot{X: 0.5, Y: 0.5},
		}
	}
	return framesMap, names
}

func atlasAnimation(manifest exportManifest) string {
	if manifest.Animation == "" {
		return "play"
	}
	return manifest.Animation
}

func atlasMeta(manifest exportManifest, animation string, frameCount int) tpMeta {
	originX, originY := 0.0, 0.0
	sourceW, sourceH := 0, 0
	if len(manifest.Frames) > 0 {
		originX = float64(manifest.Frames[0].Width) / 2
		originY = float64(manifest.Frames[0].Height) / 2
		sourceW, sourceH = manifest.Frames[0].Width, manifest.Frames[0].Height
	}
	loop := manifest.Mode == "loop" || manifest.Mode == "pingPong" || manifest.Mode == ""
	return tpMeta{
		App: "OpenBone", URL: "https://github.com/UXCentury/open-bone",
		Version: "1.0", Image: "sheet." + manifest.Sheet.Format, Format: "RGBA8888",
		Size: tpSize{W: manifest.Sheet.Width, H: manifest.Sheet.Height}, Scale: "1",
		OpenBone: tpOpenBoneMeta{
			Clips:      []tpClipMeta{{Name: animation, FPS: manifest.FPS, Loop: loop, Frames: frameCount}},
			Origin:     tpPivot{X: originX, Y: originY},
			SourceSize: tpSize{W: sourceW, H: sourceH},
		},
	}
}

func texturePackerHash(manifest exportManifest) ([]byte, error) {
	if len(manifest.Frames) == 0 {
		return nil, fmt.Errorf("нет кадров для TexturePacker JSON")
	}
	framesMap, names := atlasFrameData(manifest)
	animation := atlasAnimation(manifest)
	atlas := tpAtlas{
		Frames:     framesMap,
		Animations: map[string][]string{animation: names},
		Meta:       atlasMeta(manifest, animation, len(names)),
	}
	return json.MarshalIndent(atlas, "", "  ")
}

// texturePackerArray — тот же атлас, но кадры списком с filename (JSON Array):
// этот формат читают Phaser, Pixi и другие загрузчики.
func texturePackerArray(manifest exportManifest) ([]byte, error) {
	if len(manifest.Frames) == 0 {
		return nil, fmt.Errorf("нет кадров для TexturePacker JSON")
	}
	framesMap, names := atlasFrameData(manifest)
	animation := atlasAnimation(manifest)
	frames := make([]tpArrayFrame, 0, len(names))
	for _, name := range names {
		frames = append(frames, tpArrayFrame{Filename: name, tpFrame: framesMap[name]})
	}
	atlas := tpArrayAtlas{
		Frames:     frames,
		Animations: map[string][]string{animation: names},
		Meta:       atlasMeta(manifest, animation, len(names)),
	}
	return json.MarshalIndent(atlas, "", "  ")
}
