package unimate

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ollama-loadbalancer/internal/genartifact"
	"ollama-loadbalancer/internal/genjob"
)

//go:embed mockdata/mock-animation.glb
var mockAnimationGLB []byte

// mockEngine — встроенная синтетика: валидный анимированный GLB (1 skin,
// LINEAR-клип) и превью PNG без GPU, весов и Docker. Она не притворяется
// UniMate: реальный рендер даёт только tools/unimate-bridge.
type mockEngine struct {
	spec  EngineSpec
	steps int
	delay time.Duration
}

func newMockEngine(spec EngineSpec, opts Options) *mockEngine {
	return &mockEngine{spec: spec, steps: opts.MockSteps, delay: opts.MockDelay}
}

func (m *mockEngine) ID() string                        { return m.spec.ID }
func (m *mockEngine) Kind() string                      { return m.spec.Kind }
func (m *mockEngine) Protocol() string                  { return m.spec.Protocol }
func (m *mockEngine) Spec() EngineSpec                  { return m.spec }
func (m *mockEngine) Models() []ModelSpec               { return m.spec.Models }
func (m *mockEngine) CancelGenerating() bool            { return true }
func (m *mockEngine) DefaultModel() (ModelSpec, bool)   { return defaultModel(m.spec.Models) }
func (m *mockEngine) Model(id string) (ModelSpec, bool) { return findModel(m.spec.Models, id) }

func (m *mockEngine) Health(ctx context.Context) error               { return nil }
func (m *mockEngine) Load(ctx context.Context, model string) error   { return ErrLifecycleUnsupported }
func (m *mockEngine) Unload(ctx context.Context, model string) error { return ErrLifecycleUnsupported }

// Preprocess — синтетическая разметка: копирует/подставляет GLB, пишет
// валидные cond.npy, preview.png, summary.json. Суставы считаются по
// загруженному GLB/glTF, если их можно прочитать.
func (m *mockEngine) Preprocess(ctx context.Context, req PreprocessRequest) error {
	if req.AssetDir == "" {
		return newError("preprocess_failed", "mock preprocess: не задан каталог актива")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if err := os.MkdirAll(req.AssetDir, 0o755); err != nil {
		return newError("preprocess_failed", "mock preprocess: каталог актива: "+err.Error())
	}
	name := SafeName(req.AssetName)
	if name == "" {
		name = "asset"
		if req.InputPath != "" {
			name = SafeName(strings.TrimSuffix(filepath.Base(req.InputPath), filepath.Ext(req.InputPath)))
			if name == "" {
				name = "asset"
			}
		}
	}
	// Канонический GLB. Настоящий rig_preprocess пересобирает меш в
	// канонической позе; синтетика для .glb просто копирует риг (это законный
	// GLB), а для остальных форматов подставляет валидную анимированную
	// заглушку — нам важно проверить конвейер, а не геометрию.
	canonicalPath := filepath.Join(req.AssetDir, name+".glb")
	if strings.EqualFold(filepath.Ext(req.InputPath), ".glb") {
		data, err := os.ReadFile(req.InputPath)
		if err != nil {
			return newError("preprocess_failed", "mock preprocess: чтение рига: "+err.Error())
		}
		if err := os.WriteFile(canonicalPath, data, 0o644); err != nil {
			return newError("preprocess_failed", "mock preprocess: запись канонического GLB: "+err.Error())
		}
	} else if err := os.WriteFile(canonicalPath, mockAnimationGLB, 0o644); err != nil {
		return newError("preprocess_failed", "mock preprocess: запись заглушки: "+err.Error())
	}

	joints, names, _ := ReadRigInfo(req.InputPath, strings.TrimPrefix(strings.ToLower(filepath.Ext(req.InputPath)), "."))
	if joints <= 0 {
		joints = 2
		names = nil
	}
	rightRaw, leftRaw, rightClean, leftClean := pickFacePairNames(names)

	if _, err := genartifact.WriteNPY(req.AssetDir, "cond.npy"); err != nil {
		return newError("preprocess_failed", "mock preprocess: cond.npy: "+err.Error())
	}
	if _, err := genartifact.WritePNG(req.AssetDir, "preview.png"); err != nil {
		return newError("preprocess_failed", "mock preprocess: preview.png: "+err.Error())
	}
	limit := DefaultMaxJointCount + 1
	summary := map[string]any{
		"name":            name,
		"profile":         "mock",
		"inputs":          []string{req.InputPath},
		"animated":        false,
		"annotate":        "rule",
		"annotate_names":  "rule",
		"annotate_face":   "rule",
		"stats_dataset":   "general",
		"n_joints_export": joints,
		"n_joints":        joints,
		"model_joint_limit": map[string]any{
			"max_joints": limit,
			"source":     "mock",
			"fits":       joints <= limit,
		},
		"face_pair": map[string]any{
			"r_hip":  map[string]any{"raw": rightRaw, "clean": rightClean},
			"l_hip":  map[string]any{"raw": leftRaw, "clean": leftClean},
			"source": "mock",
		},
		"canonical_glb": name + ".glb",
		"cond":          "cond.npy",
		"preview":       "preview.png",
		"notes":         []string{},
		"n_clips":       0,
	}
	if _, err := genartifact.WriteJSON(req.AssetDir, "summary.json", summary); err != nil {
		return newError("preprocess_failed", "mock preprocess: summary.json: "+err.Error())
	}
	return nil
}

// pickFacePairNames — выбрать пару «правая/левая» для mock-разметки.
// Ищем суставы с Thigh, иначе любые L/R или Left/Right, иначе первые два.
func pickFacePairNames(names []string) (rightRaw, leftRaw, rightClean, leftClean string) {
	rightRaw, leftRaw = "", ""
	for _, n := range names {
		lower := strings.ToLower(n)
		if strings.Contains(lower, "thigh") {
			if rightRaw == "" && (strings.Contains(lower, "r thigh") || strings.Contains(lower, "right") || strings.Contains(lower, "_r_")) {
				rightRaw = n
			}
			if leftRaw == "" && (strings.Contains(lower, "l thigh") || strings.Contains(lower, "left") || strings.Contains(lower, "_l_")) {
				leftRaw = n
			}
		}
	}
	if rightRaw == "" || leftRaw == "" {
		for _, n := range names {
			lower := strings.ToLower(n)
			if rightRaw == "" && (strings.Contains(lower, "right") || strings.Contains(lower, " r ") || strings.Contains(lower, "_r")) {
				rightRaw = n
			}
			if leftRaw == "" && (strings.Contains(lower, "left") || strings.Contains(lower, " l ") || strings.Contains(lower, "_l")) {
				leftRaw = n
			}
		}
	}
	if rightRaw == "" && len(names) >= 2 {
		rightRaw = names[1]
	}
	if leftRaw == "" && len(names) >= 1 {
		leftRaw = names[0]
	}
	rightClean = cleanMockLabel(rightRaw, "Right Thigh")
	leftClean = cleanMockLabel(leftRaw, "Left Thigh")
	if rightClean == leftClean {
		rightClean, leftClean = "Right Thigh", "Left Thigh"
	}
	return rightRaw, leftRaw, rightClean, leftClean
}

func cleanMockLabel(raw, fallback string) string {
	if raw == "" {
		return fallback
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "r thigh"), strings.Contains(lower, "right thigh"):
		return "Right Thigh"
	case strings.Contains(lower, "l thigh"), strings.Contains(lower, "left thigh"):
		return "Left Thigh"
	}
	return raw
}

func (m *mockEngine) Generate(ctx context.Context, req Request, onProgress func(percent int, stage string)) ([]genjob.Artifact, error) {
	steps := m.steps
	if steps <= 0 {
		steps = DefaultMockSteps
	}
	for i := 1; i <= steps; i++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(m.delay):
		}
		stage := "sampling"
		if i*100/steps > 55 {
			stage = "animating"
		}
		onProgress(i*85/steps, stage)
	}
	reps := req.NumRepetitions
	if reps <= 0 {
		reps = 1
	}
	name, needed, ok := NormalizeRequestFormat(req.Format)
	if !ok {
		return nil, newError("bad_format", fmt.Sprintf("mock: формат %q не поддержан", req.Format))
	}
	_ = name
	out := make([]genjob.Artifact, 0, reps*3)
	for rep := 0; rep < reps; rep++ {
		base := ArtifactBase(req.AssetName, req.Prompt, rep, reps)
		glbPath := filepath.Join(req.OutputDir, base+".glb")
		if err := os.WriteFile(glbPath, mockAnimationGLB, 0o644); err != nil {
			return nil, newError("export_failed", "mock: запись GLB: "+err.Error())
		}
		if st, err := os.Stat(glbPath); err == nil {
			out = append(out, genjob.Artifact{Name: base + ".glb", Format: "glb", Size: st.Size(), Path: glbPath})
		}
		if containsString(needed, "fbx") {
			art, err := genartifact.WriteFBX(req.OutputDir, base+".fbx")
			if err != nil {
				return nil, newError("export_failed", "mock: запись FBX: "+err.Error())
			}
			out = append(out, art)
		}
		art, err := genartifact.WritePNG(req.OutputDir, base+".png")
		if err != nil {
			return nil, newError("export_failed", "mock: запись PNG: "+err.Error())
		}
		out = append(out, art)
	}
	return out, nil
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
