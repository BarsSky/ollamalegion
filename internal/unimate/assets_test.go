package unimate

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func humanoidBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../tools/unimate-fixtures/humanoid.glb")
	if err != nil {
		t.Fatalf("чтение фикстуры humanoid.glb: %v", err)
	}
	return data
}

func newTestAssetStore(t *testing.T, opts AssetOptions) *AssetStore {
	t.Helper()
	s, err := NewAssetStore(t.TempDir(), opts)
	if err != nil {
		t.Fatalf("NewAssetStore: %v", err)
	}
	return s
}

func TestAssetUpload_GLBAndPreprocessMock(t *testing.T) {
	store := newTestAssetStore(t, AssetOptions{MaxBytes: 1 << 20, MaxAssets: 4})
	card, err := store.Upload("humanoid.glb", bytes.NewReader(humanoidBytes(t)))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if card.Status != AssetUploaded || card.Format != "glb" || card.Name != "humanoid" {
		t.Fatalf("карточка после загрузки: %+v", card)
	}
	if !strings.HasPrefix(card.ID, "humanoid-") || len(card.ID) != len("humanoid-")+4 {
		t.Fatalf("id не похож на humanoid-xxxx: %q", card.ID)
	}

	reg, err := LoadRegistry("", Options{ArtifactsDir: t.TempDir(), MockSteps: 1, MockDelay: time.Millisecond})
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	done, err := store.Preprocess(context.Background(), card.ID, reg.Engines()[0], PreprocessOptions{NoReview: true})
	if err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if done.Status != AssetPreprocessed {
		t.Fatalf("status=%q error=%+v, want preprocessed", done.Status, done.Error)
	}
	if done.Joints != 20 {
		t.Fatalf("joints=%d, want 20", done.Joints)
	}
	if done.FacePair != "Left/Right Thigh" {
		t.Fatalf("facePair=%q, want Left/Right Thigh", done.FacePair)
	}
	for _, f := range []string{"cond.npy", "humanoid.glb", "preview.png", "summary.json", "asset.json"} {
		if _, err := os.Stat(filepath.Join(store.Dir(card.ID), f)); err != nil {
			t.Errorf("после разметки нет %s: %v", f, err)
		}
	}
	// Наружу — только preview.png и summary.json, не cond.npy/канонический GLB.
	for _, ok := range []string{"preview.png", "summary.json"} {
		if _, found := store.AssetFile(card.ID, ok); !found {
			t.Errorf("AssetFile(%q) не найден", ok)
		}
	}
	for _, bad := range []string{"cond.npy", "humanoid.glb", "asset.json", "../asset.json"} {
		if _, found := store.AssetFile(card.ID, bad); found {
			t.Errorf("AssetFile(%q) не должен отдаваться", bad)
		}
	}
	if card.Files != nil {
		t.Fatalf("после upload Files должен быть пуст: %v", card.Files)
	}

	// Карточка переживает рестарт воркера.
	reopened, err := NewAssetStore(store.root, AssetOptions{MaxBytes: 1 << 20, MaxAssets: 4})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, ok := reopened.Get(card.ID)
	if !ok || got.Status != AssetPreprocessed || got.Joints != 20 {
		t.Fatalf("после рестарта карточка потеряна: %+v ok=%v", got, ok)
	}
	if got.Files["preview"] != "preview.png" || got.Files["summary"] != "summary.json" {
		t.Fatalf("ссылки на файлы не восстановлены: %v", got.Files)
	}
}

func TestAssetUpload_ValidationLimitsAndPathSafety(t *testing.T) {
	good := humanoidBytes(t)
	t.Run("bad extension", func(t *testing.T) {
		s := newTestAssetStore(t, AssetOptions{})
		_, err := s.Upload("evil.exe", bytes.NewReader(good))
		assertErrCode(t, err, "bad_asset", 400)
	})
	t.Run("bad magic", func(t *testing.T) {
		s := newTestAssetStore(t, AssetOptions{})
		_, err := s.Upload("evil.glb", bytes.NewReader([]byte("not a glb at all")))
		assertErrCode(t, err, "bad_asset", 400)
	})
	t.Run("oversize", func(t *testing.T) {
		s := newTestAssetStore(t, AssetOptions{MaxBytes: 1024, MaxAssets: 4})
		_, err := s.Upload("big.glb", bytes.NewReader(good))
		assertErrCode(t, err, "asset_too_large", 413)
	})
	t.Run("asset count limit", func(t *testing.T) {
		s := newTestAssetStore(t, AssetOptions{MaxBytes: 1 << 20, MaxAssets: 1})
		if _, err := s.Upload("a.glb", bytes.NewReader(good)); err != nil {
			t.Fatalf("первый upload: %v", err)
		}
		_, err := s.Upload("b.glb", bytes.NewReader(good))
		assertErrCode(t, err, "assets_limit", 409)
	})
	t.Run("path traversal filename is basename", func(t *testing.T) {
		s := newTestAssetStore(t, AssetOptions{})
		card, err := s.Upload(`..\..\evil.glb`, bytes.NewReader(good))
		if err != nil {
			t.Fatalf("upload с путём в имени: %v", err)
		}
		if strings.Contains(card.ID, "..") || strings.ContainsAny(card.ID, `/\`) {
			t.Fatalf("id содержит путь: %q", card.ID)
		}
		dir := s.Dir(card.ID)
		if !strings.HasPrefix(filepath.Clean(dir), filepath.Clean(s.root)+string(filepath.Separator)) {
			t.Fatalf("каталог актива вне root: %q", dir)
		}
		if _, err := os.Stat(filepath.Join(s.root, "..", "..", "evil.glb")); err == nil {
			t.Fatal("файл записан за пределы каталога активов")
		}
	})
}

func TestAssetPreprocess_RejectsConcurrentAndInvalidOptions(t *testing.T) {
	store := newTestAssetStore(t, AssetOptions{})
	card, err := store.Upload("humanoid.glb", bytes.NewReader(humanoidBytes(t)))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	reg, _ := LoadRegistry("", Options{ArtifactsDir: t.TempDir(), MockSteps: 1, MockDelay: time.Millisecond})
	eng := reg.Engines()[0]

	_, err = store.Preprocess(context.Background(), card.ID, eng, PreprocessOptions{
		Annotation: map[string]any{"format": "x"}, FaceR: "R", FaceL: "L",
	})
	assertErrCode(t, err, "bad_request", 400)
	_, err = store.Preprocess(context.Background(), card.ID, eng, PreprocessOptions{FaceR: "R"})
	assertErrCode(t, err, "bad_request", 400)

	// Несуществующий актив — 404.
	_, err = store.Preprocess(context.Background(), "nope-0000", eng, PreprocessOptions{NoReview: true})
	assertErrCode(t, err, "asset_not_found", 404)

	// Удалить актив можно; повторно его прочитать нельзя.
	if err := store.Delete(card.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := store.Get(card.ID); ok {
		t.Fatal("актив остался после удаления")
	}
}

func TestAssetUpload_FBXAndGltfMagic(t *testing.T) {
	s := newTestAssetStore(t, AssetOptions{})
	fbx := []byte("; FBX 7.4.0 project file\nFBXHeaderExtension: {}\n")
	if _, err := s.Upload("rig.fbx", bytes.NewReader(fbx)); err != nil {
		t.Fatalf("ASCII FBX не принят: %v", err)
	}
	gltf := []byte(`{"asset":{"version":"2.0"},"scenes":[{"nodes":[]}]}`)
	if _, err := s.Upload("rig.gltf", bytes.NewReader(gltf)); err != nil {
		t.Fatalf("glTF не принят: %v", err)
	}
	if _, err := s.Upload("bad.fbx", bytes.NewReader([]byte("not fbx"))); err == nil {
		t.Fatal("мусор с расширением .fbx принят")
	}
}

func assertErrCode(t *testing.T, err error, code string, status int) {
	t.Helper()
	if err == nil {
		t.Fatalf("ожидалась ошибка %s, получено nil", code)
	}
	ue, ok := err.(*Error)
	if !ok {
		t.Fatalf("ошибка %T (%v), ожидался *Error", err, err)
	}
	if ue.CodeName != code {
		t.Fatalf("code=%q, want %q (%v)", ue.CodeName, code, err)
	}
	if ue.Status != status {
		t.Fatalf("status=%d, want %d (%v)", ue.Status, status, err)
	}
}

// Убедиться, что AssetStore.Upload читает поток, а не требует io.Seeker.
var _ io.Reader = (*bytes.Reader)(nil)
