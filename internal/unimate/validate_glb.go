package unimate

// validate_glb.go — контракт артефакта-анимации (R903).
//
// UniMate-движок молча пропускает STEP-треки и прочие вещи, которые наш
// рендер не понимает; поэтому воркер после каждого done проверяет GLB сам.
// Требования контракта:
//   - ровно 1 skin;
//   - есть анимация, все сэмплеры LINEAR (пустое значение = LINEAR по
//     умолчанию glTF);
//   - нет morph targets;
//   - есть вершины (POSITION) и индексы, ссылки на аксессоры корректны.
//
// Нарушение → job failed с кодом artifact_contract_violation.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

const (
	glbMagic       = 0x46546C67
	glbChunkJSON   = 0x4E4F534A
	glbChunkBIN    = 0x004E4942
	glbHeaderBytes = 12
)

// GLTFInfo — минимальное описание документа для проверки и для mock-разметки.
type GLTFInfo struct {
	Asset struct {
		Version string `json:"version"`
	} `json:"asset"`
	Skins []struct {
		Name   string `json:"name"`
		Joints []int  `json:"joints"`
	} `json:"skins"`
	Animations []struct {
		Name     string `json:"name"`
		Samplers []struct {
			Interpolation string `json:"interpolation"`
		} `json:"samplers"`
		Channels []struct {
			Target struct {
				Node int    `json:"node"`
				Path string `json:"path"`
			} `json:"target"`
		} `json:"channels"`
	} `json:"animations"`
	Meshes []struct {
		Primitives []struct {
			Attributes map[string]int `json:"attributes"`
			Indices    *int           `json:"indices"`
			Targets    []any          `json:"targets"`
		} `json:"primitives"`
	} `json:"meshes"`
	Accessors []struct {
		Type          string `json:"type"`
		ComponentType int    `json:"componentType"`
		Count         int    `json:"count"`
	} `json:"accessors"`
	Nodes []struct {
		Name string `json:"name"`
	} `json:"nodes"`
}

// ParseGLB — разобрать контейнер GLB и вернуть JSON-документ.
func ParseGLB(data []byte) (*GLTFInfo, error) {
	if len(data) < glbHeaderBytes {
		return nil, fmt.Errorf("файл короче заголовка GLB (%d байт)", len(data))
	}
	if magic := binary.LittleEndian.Uint32(data[0:4]); magic != glbMagic {
		return nil, fmt.Errorf("не GLB: magic 0x%08x, ожидался glTF", magic)
	}
	if version := binary.LittleEndian.Uint32(data[4:8]); version != 2 {
		return nil, fmt.Errorf("версия GLB %d, ожидалась 2", version)
	}
	total := int(binary.LittleEndian.Uint32(data[8:12]))
	if total < glbHeaderBytes || total > len(data) {
		return nil, fmt.Errorf("длина GLB %d не совпадает с файлом %d", total, len(data))
	}
	off := glbHeaderBytes
	var jsonBody []byte
	for off+8 <= total {
		clen := int(binary.LittleEndian.Uint32(data[off : off+4]))
		ctype := binary.LittleEndian.Uint32(data[off+4 : off+8])
		off += 8
		if clen < 0 || off+clen > total {
			return nil, fmt.Errorf("чанк GLB выходит за пределы файла")
		}
		if ctype == glbChunkJSON && jsonBody == nil {
			jsonBody = data[off : off+clen]
		}
		off += clen
	}
	if jsonBody == nil {
		return nil, fmt.Errorf("в GLB нет JSON-чанка")
	}
	var info GLTFInfo
	dec := json.NewDecoder(bytes.NewReader(jsonBody))
	if err := dec.Decode(&info); err != nil {
		return nil, fmt.Errorf("JSON-чанк GLB: %w", err)
	}
	return &info, nil
}

// ParseGLTFBytes — разобрать .gltf (JSON-документ).
func ParseGLTFBytes(data []byte) (*GLTFInfo, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var info GLTFInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("JSON glTF: %w", err)
	}
	return &info, nil
}

// ReadGLBFile — прочитать GLB с диска.
func ReadGLBFile(path string) (*GLTFInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseGLB(data)
}

// ReadRigInfo — число суставов и их имена у рига (GLB/glTF). Для FBX и
// нечитаемых файлов возвращает 0, nil — это не ошибка загрузки, а отсутствие
// структурной информации для mock-разметки.
func ReadRigInfo(path, format string) (joints int, names []string, err error) {
	var info *GLTFInfo
	switch strings.ToLower(format) {
	case "glb":
		info, err = ReadGLBFile(path)
	case "gltf":
		var data []byte
		data, err = os.ReadFile(path)
		if err == nil {
			info, err = ParseGLTFBytes(data)
		}
	default:
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	if len(info.Skins) == 0 {
		return 0, nil, nil
	}
	joints = len(info.Skins[0].Joints)
	for _, ni := range info.Skins[0].Joints {
		if ni >= 0 && ni < len(info.Nodes) {
			names = append(names, info.Nodes[ni].Name)
		} else {
			names = append(names, "")
		}
	}
	return joints, names, nil
}

// ValidateGLB проверяет артефакт-анимацию по контракту движка.
func ValidateGLB(path string) error {
	info, err := ReadGLBFile(path)
	if err != nil {
		return contractViolation("GLB не читается: %v", err)
	}
	if !strings.HasPrefix(info.Asset.Version, "2.") {
		return contractViolation("asset.version=%q, ожидался glTF 2.x", info.Asset.Version)
	}
	if len(info.Skins) != 1 {
		return contractViolation("skins=%d, ожидался ровно 1 skin", len(info.Skins))
	}
	for _, ji := range info.Skins[0].Joints {
		if ji < 0 || ji >= len(info.Nodes) {
			return contractViolation("skin ссылается на несуществующий узел %d", ji)
		}
	}
	if len(info.Animations) == 0 {
		return contractViolation("нет ни одной анимации (клипа)")
	}
	for _, anim := range info.Animations {
		if len(anim.Samplers) == 0 {
			return contractViolation("анимация %q не содержит сэмплеров", anim.Name)
		}
		for si, sampler := range anim.Samplers {
			interp := strings.ToUpper(strings.TrimSpace(sampler.Interpolation))
			if interp == "" {
				interp = "LINEAR"
			}
			if interp != "LINEAR" {
				return contractViolation("анимация %q, сэмплер %d: interpolation=%q, допустим только LINEAR", anim.Name, si, sampler.Interpolation)
			}
		}
	}
	hasPosIdx := false
	for _, mesh := range info.Meshes {
		for _, prim := range mesh.Primitives {
			if len(prim.Targets) > 0 {
				return contractViolation("morph targets запрещены (primitive.targets=%d)", len(prim.Targets))
			}
			pos, hasPos := prim.Attributes["POSITION"]
			if !hasPos || prim.Indices == nil {
				continue
			}
			if pos < 0 || pos >= len(info.Accessors) || *prim.Indices < 0 || *prim.Indices >= len(info.Accessors) {
				return contractViolation("ссылка на аксессор POSITION/indices вне таблицы accessors")
			}
			if info.Accessors[pos].Type != "VEC3" {
				return contractViolation("POSITION accessor имеет type=%q, ожидался VEC3", info.Accessors[pos].Type)
			}
			if info.Accessors[*prim.Indices].Type != "SCALAR" {
				return contractViolation("indices accessor имеет type=%q, ожидался SCALAR", info.Accessors[*prim.Indices].Type)
			}
			if info.Accessors[pos].Count == 0 || info.Accessors[*prim.Indices].Count == 0 {
				return contractViolation("пустые POSITION или indices")
			}
			hasPosIdx = true
		}
	}
	if !hasPosIdx {
		return contractViolation("нет примитива с POSITION и индексами")
	}
	return nil
}

func contractViolation(format string, args ...any) error {
	return newError("artifact_contract_violation", fmt.Sprintf(format, args...))
}
