#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""make_fixtures.py — генератор тестовых GLB для сервиса анимации UniMate.

Создаёт два файла рядом с собой:
  * humanoid.glb      — валидный скиннинг-риг на 20 костей Bip01 ...,
                        без анимации (вход сервиса «загрузить риг»);
  * mock-animation.glb — валидный анимированный GLB-заглушка: 1 skin,
                        1 клип Reconstructed_Action, только LINEAR,
                        translation+rotation, 60 ключей, без morph targets.
                        Его же использует tools/mock-unimate-engine.

Оба файла — настоящие glTF 2.0 GLB (JSON-чанк + BIN-чанк). Запуск:
    python tools/unimate-fixtures/make_fixtures.py
"""
import json
import math
import os
import struct
import sys

HERE = os.path.dirname(os.path.abspath(__file__))

# ---------------------------------------------------------------------------
# GLB writer
# ---------------------------------------------------------------------------


class GltfBuilder:
    def __init__(self, generator="OllamaLegion unimate fixture"):
        self.doc = {
            "asset": {"version": "2.0", "generator": generator},
            "scene": 0,
            "scenes": [{"nodes": []}],
            "nodes": [],
            "meshes": [],
            "skins": [],
            "animations": [],
            "accessors": [],
            "bufferViews": [],
            "buffers": [],
        }
        self.bin = bytearray()

    def add_view(self, data, target=None):
        while len(self.bin) % 4:
            self.bin.append(0)
        offset = len(self.bin)
        self.bin.extend(data)
        view = {"buffer": 0, "byteOffset": offset, "byteLength": len(data)}
        if target is not None:
            view["target"] = target
        self.doc["bufferViews"].append(view)
        return len(self.doc["bufferViews"]) - 1

    def add_accessor(self, view, component_type, count, typ, minmax=None, normalized=False):
        acc = {
            "bufferView": view,
            "componentType": component_type,
            "count": count,
            "type": typ,
        }
        if minmax:
            mn, mx = minmax
            acc["min"] = mn
            acc["max"] = mx
        if normalized:
            acc["normalized"] = True
        self.doc["accessors"].append(acc)
        return len(self.doc["accessors"]) - 1

    def write(self, path):
        while len(self.bin) % 4:
            self.bin.append(0)
        self.doc["buffers"] = [{"byteLength": len(self.bin)}]
        js = json.dumps(self.doc, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        while len(js) % 4:
            js += b" "
        total = 12 + 8 + len(js) + 8 + len(self.bin)
        with open(path, "wb") as fh:
            fh.write(struct.pack("<III", 0x46546C67, 2, total))
            fh.write(struct.pack("<II", len(js), 0x4E4F534A))
            fh.write(js)
            fh.write(struct.pack("<II", len(self.bin), 0x004E4942))
            fh.write(self.bin)
        return path


def f32(values):
    return struct.pack("<%df" % len(values), *values)


def u16(values):
    return struct.pack("<%dH" % len(values), *values)


# ---------------------------------------------------------------------------
# Mock animation (used by mock engine and tests)
# ---------------------------------------------------------------------------


def make_mock_animation(path):
    b = GltfBuilder()
    # Minimal skinned triangle, 3 vertices, 2 joints.
    positions = [
        -0.5, 0.0, 0.0,
        0.5, 0.0, 0.0,
        0.0, 1.0, 0.0,
    ]
    indices = [0, 1, 2]
    joints = [
        0, 0, 0, 0,
        1, 0, 0, 0,
        0, 0, 0, 0,
    ]
    weights = [
        1.0, 0.0, 0.0, 0.0,
        1.0, 0.0, 0.0, 0.0,
        1.0, 0.0, 0.0, 0.0,
    ]
    identity = [
        1.0, 0.0, 0.0, 0.0,
        0.0, 1.0, 0.0, 0.0,
        0.0, 0.0, 1.0, 0.0,
        0.0, 0.0, 0.0, 1.0,
    ]
    pos_acc = b.add_accessor(
        b.add_view(f32(positions), 34962), 5126, 3, "VEC3",
        minmax=([-0.5, 0.0, 0.0], [0.5, 1.0, 0.0]))
    idx_acc = b.add_accessor(b.add_view(u16(indices), 34963), 5123, 3, "SCALAR")
    jnt_acc = b.add_accessor(b.add_view(u16(joints), 34962), 5123, 3, "VEC4")
    wgt_acc = b.add_accessor(b.add_view(f32(weights), 34962), 5126, 3, "VEC4")
    ibm_acc = b.add_accessor(
        b.add_view(f32(identity + identity)), 5126, 2, "MAT4")

    # 60 keys at 30 fps (0 .. 59/30), LINEAR.
    frames = 60
    fps = 30.0
    times = [i / fps for i in range(frames)]
    root_trans = []
    root_rot = []
    child_rot = []
    for i in range(frames):
        t = i / max(1, frames - 1)
        # Small deterministic walk-like bob + forward root motion +Z.
        root_trans.extend([0.0, 0.04 * math.sin(t * math.pi * 4.0), 0.35 * t])
        ang = 0.10 * math.sin(t * math.pi * 4.0)
        root_rot.extend([0.0, math.sin(ang / 2.0), 0.0, math.cos(ang / 2.0)])
        ang2 = 0.18 * math.sin(t * math.pi * 4.0)
        child_rot.extend([math.sin(ang2 / 2.0), 0.0, 0.0, math.cos(ang2 / 2.0)])
    time_acc = b.add_accessor(
        b.add_view(f32(times)), 5126, frames, "SCALAR",
        minmax=([min(times)], [max(times)]))
    trans_acc = b.add_accessor(
        b.add_view(f32(root_trans)), 5126, frames, "VEC3")
    rot_acc = b.add_accessor(
        b.add_view(f32(root_rot)), 5126, frames, "VEC4")
    child_acc = b.add_accessor(
        b.add_view(f32(child_rot)), 5126, frames, "VEC4")

    b.doc["nodes"] = [
        {"name": "Armature", "children": [1, 3]},
        {"name": "Root", "children": [2], "translation": [0.0, 0.0, 0.0],
         "rotation": [0.0, 0.0, 0.0, 1.0]},
        {"name": "Chest", "translation": [0.0, 1.0, 0.0],
         "rotation": [0.0, 0.0, 0.0, 1.0]},
        {"name": "Mesh", "mesh": 0, "skin": 0},
    ]
    b.doc["scenes"] = [{"nodes": [0]}]
    b.doc["meshes"] = [{
        "name": "MockMesh",
        "primitives": [{
            "attributes": {"POSITION": pos_acc, "JOINTS_0": jnt_acc, "WEIGHTS_0": wgt_acc},
            "indices": idx_acc,
            "mode": 4,
        }],
    }]
    b.doc["skins"] = [{
        "name": "MockSkin",
        "joints": [1, 2],
        "skeleton": 1,
        "inverseBindMatrices": ibm_acc,
    }]
    b.doc["animations"] = [{
        "name": "Reconstructed_Action",
        "samplers": [
            {"input": time_acc, "output": trans_acc, "interpolation": "LINEAR"},
            {"input": time_acc, "output": rot_acc, "interpolation": "LINEAR"},
            {"input": time_acc, "output": child_acc, "interpolation": "LINEAR"},
        ],
        "channels": [
            {"sampler": 0, "target": {"node": 1, "path": "translation"}},
            {"sampler": 1, "target": {"node": 1, "path": "rotation"}},
            {"sampler": 2, "target": {"node": 2, "path": "rotation"}},
        ],
    }]
    return b.write(path)


# ---------------------------------------------------------------------------
# Humanoid rig: 20 Bip01 bones, skinned cube
# ---------------------------------------------------------------------------

HUMANOID_BONES = [
    ("Bip01 Pelvis", None),
    ("Bip01 Spine", "Bip01 Pelvis"),
    ("Bip01 Spine1", "Bip01 Spine"),
    ("Bip01 Chest", "Bip01 Spine1"),
    ("Bip01 Neck", "Bip01 Chest"),
    ("Bip01 Head", "Bip01 Neck"),
    ("Bip01 L Clavicle", "Bip01 Chest"),
    ("Bip01 L UpperArm", "Bip01 L Clavicle"),
    ("Bip01 L Forearm", "Bip01 L UpperArm"),
    ("Bip01 L Hand", "Bip01 L Forearm"),
    ("Bip01 R Clavicle", "Bip01 Chest"),
    ("Bip01 R UpperArm", "Bip01 R Clavicle"),
    ("Bip01 R Forearm", "Bip01 R UpperArm"),
    ("Bip01 R Hand", "Bip01 R Forearm"),
    ("Bip01 L Thigh", "Bip01 Pelvis"),
    ("Bip01 L Calf", "Bip01 L Thigh"),
    ("Bip01 L Foot", "Bip01 L Calf"),
    ("Bip01 R Thigh", "Bip01 Pelvis"),
    ("Bip01 R Calf", "Bip01 R Thigh"),
    ("Bip01 R Foot", "Bip01 R Calf"),
]


def make_humanoid(path):
    assert len(HUMANOID_BONES) == 20
    b = GltfBuilder()
    names = [n for n, _ in HUMANOID_BONES]
    idx_by_name = {n: i for i, n in enumerate(names)}
    # Node 0 = Armature; joints are nodes 1..20; node 21 = Mesh.
    nodes = [{"name": "Armature", "children": [1, 21]}]
    for i, (name, parent) in enumerate(HUMANOID_BONES):
        node = {
            "name": name,
            "translation": [0.0, 0.1 * i, 0.0],
            "rotation": [0.0, 0.0, 0.0, 1.0],
        }
        if i == 0:
            # Root's children are added below.
            pass
        nodes.append(node)
    # Parent-child links between joint nodes.
    for i, (name, parent) in enumerate(HUMANOID_BONES):
        if parent is None:
            continue
        pi = idx_by_name[parent]
        nodes[1 + pi].setdefault("children", []).append(1 + i)
    # Mesh node.
    nodes.append({"name": "Mesh", "mesh": 0, "skin": 0})

    # A box (8 vertices, 12 triangles) skinned to the root joint.
    positions = [
        -0.3, 0.0, -0.3, 0.3, 0.0, -0.3, 0.3, 0.0, 0.3, -0.3, 0.0, 0.3,
        -0.3, 1.8, -0.3, 0.3, 1.8, -0.3, 0.3, 1.8, 0.3, -0.3, 1.8, 0.3,
    ]
    indices = [
        0, 1, 2, 0, 2, 3,
        4, 6, 5, 4, 7, 6,
        0, 4, 5, 0, 5, 1,
        1, 5, 6, 1, 6, 2,
        2, 6, 7, 2, 7, 3,
        3, 7, 4, 3, 4, 0,
    ]
    joints = [0, 0, 0, 0] * 8
    weights = [1.0, 0.0, 0.0, 0.0] * 8
    identity = [
        1.0, 0.0, 0.0, 0.0,
        0.0, 1.0, 0.0, 0.0,
        0.0, 0.0, 1.0, 0.0,
        0.0, 0.0, 0.0, 1.0,
    ]
    pos_acc = b.add_accessor(
        b.add_view(f32(positions), 34962), 5126, 8, "VEC3",
        minmax=([-0.3, 0.0, -0.3], [0.3, 1.8, 0.3]))
    idx_acc = b.add_accessor(b.add_view(u16(indices), 34963), 5123, len(indices), "SCALAR")
    jnt_acc = b.add_accessor(b.add_view(u16(joints), 34962), 5123, 8, "VEC4")
    wgt_acc = b.add_accessor(b.add_view(f32(weights), 34962), 5126, 8, "VEC4")
    ibm_acc = b.add_accessor(
        b.add_view(f32(identity * 20)), 5126, 20, "MAT4")

    b.doc["nodes"] = nodes
    b.doc["scenes"] = [{"nodes": [0]}]
    b.doc["meshes"] = [{
        "name": "HumanoidMesh",
        "primitives": [{
            "attributes": {"POSITION": pos_acc, "JOINTS_0": jnt_acc, "WEIGHTS_0": wgt_acc},
            "indices": idx_acc,
            "mode": 4,
        }],
    }]
    b.doc["skins"] = [{
        "name": "Bip01Skin",
        "joints": list(range(1, 21)),
        "skeleton": 1,
        "inverseBindMatrices": ibm_acc,
    }]
    return b.write(path)


def main():
    out = os.path.join(HERE, "humanoid.glb")
    make_humanoid(out)
    mock = os.path.join(HERE, "mock-animation.glb")
    make_mock_animation(mock)
    print("wrote", out)
    print("wrote", mock)
    return 0


if __name__ == "__main__":
    sys.exit(main())
