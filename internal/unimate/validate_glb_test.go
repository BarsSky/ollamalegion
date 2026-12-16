package unimate

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readGLBJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(data) < 20 {
		t.Fatalf("%s слишком короткий", path)
	}
	clen := int(binary.LittleEndian.Uint32(data[12:16]))
	if 20+clen > len(data) {
		t.Fatalf("%s: JSON-чанк за пределами файла", path)
	}
	var m map[string]any
	if err := json.Unmarshal(data[20:20+clen], &m); err != nil {
		t.Fatalf("JSON GLB: %v", err)
	}
	return m
}

func writeGLBFromDoc(t *testing.T, doc map[string]any) string {
	t.Helper()
	js, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for len(js)%4 != 0 {
		js = append(js, ' ')
	}
	total := 12 + 8 + len(js)
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0x46546C67))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(total))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(js)))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0x4E4F534A))
	buf.Write(js)
	path := filepath.Join(t.TempDir(), "artifact.glb")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestValidateGLB_MockTemplatePasses(t *testing.T) {
	if err := ValidateGLB("mockdata/mock-animation.glb"); err != nil {
		t.Fatalf("валидный шаблон не прошёл validate_glb: %v", err)
	}
}

func TestValidateGLB_ContractViolations(t *testing.T) {
	base := readGLBJSONMap(t, "mockdata/mock-animation.glb")
	cases := []struct {
		name   string
		mutate func(doc map[string]any)
		want   string
	}{
		{
			name: "STEP interpolation",
			mutate: func(doc map[string]any) {
				anim := doc["animations"].([]any)[0].(map[string]any)
				sampler := anim["samplers"].([]any)[0].(map[string]any)
				sampler["interpolation"] = "STEP"
			},
			want: "STEP",
		},
		{
			name:   "no skin",
			mutate: func(doc map[string]any) { delete(doc, "skins") },
			want:   "skins=0",
		},
		{
			name: "two skins",
			mutate: func(doc map[string]any) {
				skins := doc["skins"].([]any)
				doc["skins"] = append(skins, skins[0])
			},
			want: "skins=2",
		},
		{
			name: "morph targets",
			mutate: func(doc map[string]any) {
				prim := doc["meshes"].([]any)[0].(map[string]any)["primitives"].([]any)[0].(map[string]any)
				prim["targets"] = []any{map[string]any{}}
			},
			want: "morph",
		},
		{
			name:   "no animation",
			mutate: func(doc map[string]any) { delete(doc, "animations") },
			want:   "анимации",
		},
		{
			name: "no POSITION",
			mutate: func(doc map[string]any) {
				prim := doc["meshes"].([]any)[0].(map[string]any)["primitives"].([]any)[0].(map[string]any)
				delete(prim["attributes"].(map[string]any), "POSITION")
			},
			want: "POSITION",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := readGLBJSONMap(t, "mockdata/mock-animation.glb")
			tc.mutate(doc)
			path := writeGLBFromDoc(t, doc)
			err := ValidateGLB(path)
			if err == nil {
				t.Fatal("битый GLB прошёл проверку")
			}
			var coded interface{ Code() string }
			if !errors.As(err, &coded) || coded.Code() != "artifact_contract_violation" {
				t.Fatalf("код ошибки = %v (%v), ожидался artifact_contract_violation", err, coded)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("текст %q не содержит %q", err.Error(), tc.want)
			}
		})
	}
	_ = base
}
