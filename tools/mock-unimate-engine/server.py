#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""server.py — mock unimate-engine: контракт http_json без GPU, весов и Docker.

ЗАЧЕМ ОН. Настоящий unimate-engine — это torch/CUDA/bpy и чекпойнты
университета (CC BY-NC 4.0). Этот мок повторяет ровно HTTP-контракт
(`docs/features/unimate.ru.md` §4): /health, /preprocess, /generate (NDJSON
или один объект), /cancel, /load, /unload. Он пишет ВАЛИДНЫЙ анимированный GLB
(1 skin, LINEAR, без morph targets) и PNG-превью, поэтому воркер проходит свой
validate_glb, а сквозная проверка не требует карты.

СТАНДАРТНАЯ БИБЛИОТЕКА. Как и tools/mock-media-engine: только stdlib.

ЗАПУСК:
    python tools/mock-unimate-engine/server.py --port 18161 --token secret \\
        [--single-object] [--no-lifecycle] [--no-cancel]
ЭНДПОИНТЫ:
    GET  /health
    POST /preprocess  {assetDir, assetName, inputPath, annotation?, faceR?, faceL?, noReview}
    POST /generate    {jobId, model, assetDir, assetName, prompt, outputDir, params:{...}}
    POST /cancel      {jobId}
    POST /load|/unload {model}
    POST /mode        инъекция: failNext/failCode/failMessage/omitArtifacts/delayMs/steps

Шаблон анимации лежит рядом (mock-animation.glb); его же генерирует
tools/unimate-fixtures/make_fixtures.py.
"""
import argparse
import copy
import json
import os
import re
import shutil
import struct
import sys
import threading
import time
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
TEMPLATE = os.path.join(HERE, "mock-animation.glb")

# ---------------------------------------------------------------------------
# Имена артефактов (тот же алгоритм, что internal/unimate/names.go)
# ---------------------------------------------------------------------------


def prompt_slug(prompt):
    words = re.findall(r"[a-z0-9]+", str(prompt or "").lower())
    if len(words) >= 2 and words[0] in ("an", "a") and words[1] == "object":
        words = words[2:]
    words = words[:4]
    slug = "-".join(words)
    if len(slug) > 48:
        slug = slug[:48].strip("-")
    return slug or "animation"


def safe_name(s):
    s = os.path.basename(str(s or "").replace("\\", "/")).strip()
    s = re.sub(r"[^A-Za-z0-9._-]+", "_", s)
    return s.strip("._-")


def artifact_base(asset_name, prompt, rep, num_reps):
    base = safe_name(asset_name) or "asset"
    base += "-" + prompt_slug(prompt)
    if num_reps > 1:
        base += "-rep%d" % (rep + 1)
    return base


# ---------------------------------------------------------------------------
# Минимальные валидные контейнеры: NPY, PNG, FBX
# ---------------------------------------------------------------------------


def write_npy(path):
    header = "{'descr': '<f4', 'fortran_order': False, 'shape': (1, 1), }"
    header_len = len(header) + 1
    if (10 + header_len) % 64:
        header_len += 64 - ((10 + header_len) % 64)
    header = header + " " * (header_len - len(header) - 1) + "\n"
    with open(path, "wb") as fh:
        fh.write(b"\x93NUMPY\x01\x00")
        fh.write(struct.pack("<H", header_len))
        fh.write(header.encode("ascii"))
        fh.write(b"\x00\x00\x00\x00")


def write_png(path, w=160, h=90):
    rows = []
    for y in range(h):
        row = bytearray([0])
        for x in range(w):
            row.extend((17 + x * 40 // w, 42 + y * 110 // h, 90 + x * 80 // w))
        rows.append(bytes(row))
    raw = b"".join(rows)

    def chunk(tag, data):
        return (struct.pack(">I", len(data)) + tag + data
                + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF))

    png = b"\x89PNG\r\n\x1a\n"
    png += chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
    png += chunk(b"IDAT", zlib.compress(raw, 6))
    png += chunk(b"IEND", b"")
    with open(path, "wb") as fh:
        fh.write(png)


def write_fbx(path):
    body = """; FBX 7.4.0 project file
FBXHeaderExtension:  {
    FBXHeaderVersion: 1003
    FBXVersion: 7400
    Creator: "OllamaLegion mock unimate engine"
}
GlobalSettings:  {
    Version: 1000
}
Objects:  {
}
Connections:  {
}
"""
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(body)


# ---------------------------------------------------------------------------
# Разбор входного рига (GLB/glTF): число суставов и их имена
# ---------------------------------------------------------------------------


def glb_json(path):
    try:
        with open(path, "rb") as fh:
            data = fh.read()
        if len(data) < 12 or data[:4] != b"glTF":
            return None
        total = struct.unpack_from("<I", data, 8)[0]
        off = 12
        while off + 8 <= min(total, len(data)):
            clen, ctype = struct.unpack_from("<II", data, off)
            off += 8
            if ctype == 0x4E4F534A:
                return json.loads(data[off:off + clen].decode("utf-8"))
            off += clen
    except Exception:
        return None
    return None


def rig_joint_info(path):
    if not path or not os.path.isfile(path):
        return 0, []
    doc = None
    if path.lower().endswith(".glb"):
        doc = glb_json(path)
    elif path.lower().endswith(".gltf"):
        try:
            with open(path, encoding="utf-8") as fh:
                doc = json.load(fh)
        except Exception:
            doc = None
    if not isinstance(doc, dict):
        return 0, []
    skins = doc.get("skins") or []
    nodes = doc.get("nodes") or []
    if not skins:
        return 0, []
    names = []
    for idx in skins[0].get("joints", []):
        if isinstance(idx, int) and 0 <= idx < len(nodes):
            names.append(str(nodes[idx].get("name", "")))
        else:
            names.append("")
    return len(names), names


def pick_face_pair(names):
    right = left = ""
    for n in names:
        low = n.lower()
        if "thigh" in low:
            if not right and ("r thigh" in low or "right" in low or "_r_" in low):
                right = n
            if not left and ("l thigh" in low or "left" in low or "_l_" in low):
                left = n
    if not right:
        right = names[1] if len(names) > 1 else (names[0] if names else "")
    if not left:
        left = names[0] if names else ""
    return right, left


def clean_label(raw, side):
    low = raw.lower()
    if "thigh" in low:
        return side + " Thigh"
    if "right" in low or "r thigh" in low or "_r" in low:
        return "Right " + (raw.replace("right", "").replace("_r", "").strip() or "Bone")
    if "left" in low or "l thigh" in low or "_l" in low:
        return "Left " + (raw.replace("left", "").replace("_l", "").strip() or "Bone")
    return raw or (side + " Thigh")


# ---------------------------------------------------------------------------
# Состояние процесса и инъекции
# ---------------------------------------------------------------------------


class Runtime(object):
    def __init__(self, args):
        self.lock = threading.Lock()
        self.delay_ms = args.delay_ms
        self.steps = args.steps
        self.fail_next = False
        self.fail_code = "sampling_failed"
        self.fail_message = "инъекция отказа mock-движка"
        self.omit_artifacts = False
        self.no_lifecycle = args.no_lifecycle
        self.no_cancel = args.no_cancel
        self.single_object = args.single_object
        self.active = {}

    def snapshot_run(self):
        with self.lock:
            cfg = {
                "delay_ms": self.delay_ms, "steps": self.steps,
                "fail": self.fail_next, "fail_code": self.fail_code,
                "fail_message": self.fail_message, "omit": self.omit_artifacts,
            }
            self.fail_next = False
            return cfg

    def update(self, req):
        with self.lock:
            if "failNext" in req and req["failNext"] is not None:
                self.fail_next = bool(req["failNext"])
            if req.get("failCode"):
                self.fail_code = str(req["failCode"])
            if req.get("failMessage"):
                self.fail_message = str(req["failMessage"])
            if "delayMs" in req and req["delayMs"] is not None:
                self.delay_ms = max(0, int(req["delayMs"]))
            if "steps" in req and req["steps"] is not None:
                self.steps = max(1, int(req["steps"]))
            if "omitArtifacts" in req and req["omitArtifacts"] is not None:
                self.omit_artifacts = bool(req["omitArtifacts"])
            if "singleObject" in req and req["singleObject"] is not None:
                self.single_object = bool(req["singleObject"])


# ---------------------------------------------------------------------------
# HTTP
# ---------------------------------------------------------------------------


class Handler(BaseHTTPRequestHandler):
    server_version = "mock-unimate-engine/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        # Только путь/код запроса; тело и prompt не логируются (R761).
        sys.stderr.write("mock-unimate-engine: " + (fmt % args) + "\n")

    def _auth_ok(self):
        if not self.server.token:
            return True
        return self.headers.get("X-API-Token") == self.server.token

    def _read_json(self, limit=1 << 20):
        try:
            length = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            length = 0
        if length <= 0:
            return {}
        raw = self.rfile.read(min(length, limit))
        if not raw:
            return {}
        try:
            return json.loads(raw.decode("utf-8"))
        except ValueError:
            return {}

    def _send_json(self, status, payload):
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError, OSError):
            pass

    def _error(self, status, code, message):
        self._send_json(status, {"error": {"code": code, "message": message}})

    def _start_stream(self):
        self.send_response(200)
        self.send_header("Content-Type", "application/x-ndjson; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Connection", "close")
        self.end_headers()
        self.close_connection = True

    def _send_event(self, obj):
        line = json.dumps(obj, ensure_ascii=False) + "\n"
        try:
            self.wfile.write(line.encode("utf-8"))
            self.wfile.flush()
            return True
        except (BrokenPipeError, ConnectionResetError, OSError):
            return False

    # --- GET ---------------------------------------------------------------
    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/health":
            self._send_json(200, {"status": "ok", "service": "mock-unimate-engine"})
            return
        if not self._auth_ok():
            self._error(401, "unauthorized", "нужен X-API-Token")
            return
        if path == "/capabilities":
            self._send_json(200, {
                "engines": [{"id": "mock-unimate", "status": "ready",
                             "models": [{"id": "mock-walk", "formats": ["glb", "fbx", "png"]}]}],
                "lifecycle": not self.server.runtime.no_lifecycle,
                "cancelGenerating": not self.server.runtime.no_cancel,
            })
            return
        self._error(404, "not_found", "неизвестный путь")

    # --- POST --------------------------------------------------------------
    def do_POST(self):
        path = self.path.split("?", 1)[0]
        if not self._auth_ok():
            self._error(401, "unauthorized", "нужен X-API-Token")
            return
        if path == "/mode":
            self.server.runtime.update(self._read_json())
            self._send_json(200, {"status": "ok"})
            return
        if path == "/cancel":
            self._handle_cancel()
            return
        if path in ("/load", "/unload"):
            if self.server.runtime.no_lifecycle:
                self._error(501, "lifecycle_unsupported", "мок грузит модель лениво")
                return
            self._send_json(200, {"status": "ok", "op": path[1:]})
            return
        if path == "/preprocess":
            self._handle_preprocess()
            return
        if path == "/generate":
            self._handle_generate()
            return
        self._error(404, "not_found", "неизвестный путь")

    def _handle_cancel(self):
        if self.server.runtime.no_cancel:
            self._error(404, "cancel_unsupported", "мок не умеет отменять в полёте")
            return
        req = self._read_json()
        job_id = str(req.get("jobId") or "")
        with self.server.runtime.lock:
            job = self.server.runtime.active.get(job_id)
            if job is not None:
                job["cancelled"] = True
        self._send_json(200, {"status": "ok", "jobId": job_id})

    def _handle_preprocess(self):
        req = self._read_json()
        asset_dir = str(req.get("assetDir") or "")
        if not asset_dir or not os.path.isdir(asset_dir):
            self._error(400, "bad_request", "нужен существующий assetDir")
            return
        input_path = str(req.get("inputPath") or "")
        if not input_path:
            for ent in os.listdir(asset_dir):
                if ent.startswith("upload."):
                    input_path = os.path.join(asset_dir, ent)
                    break
        names = []
        joints = 0
        if input_path:
            joints, names = rig_joint_info(input_path)
        if joints <= 0:
            joints, names = 2, ["Root", "Chest"]
        asset_name = safe_name(req.get("assetName") or "") or "asset"
        canonical = os.path.join(asset_dir, asset_name + ".glb")
        try:
            if input_path and input_path.lower().endswith(".glb") and os.path.isfile(input_path):
                if os.path.abspath(input_path) != os.path.abspath(canonical):
                    shutil.copyfile(input_path, canonical)
            else:
                # .gltf/.fbx мок не конвертирует; подставляем валидную заглушку.
                shutil.copyfile(TEMPLATE, canonical)
            write_npy(os.path.join(asset_dir, "cond.npy"))
            write_png(os.path.join(asset_dir, "preview.png"))
        except OSError as exc:
            self._error(500, "preprocess_failed", str(exc))
            return
        right_raw, left_raw = pick_face_pair(names)
        right_clean = clean_label(right_raw, "Right")
        left_clean = clean_label(left_raw, "Left")
        if right_clean == left_clean:
            right_clean, left_clean = "Right Thigh", "Left Thigh"
        summary = {
            "name": asset_name,
            "profile": "mock",
            "inputs": [input_path] if input_path else [],
            "animated": False,
            "annotate": "rule",
            "annotate_names": "rule",
            "annotate_face": "rule",
            "stats_dataset": "general",
            "n_joints_export": joints,
            "n_joints": joints,
            "model_joint_limit": {"max_joints": 71, "source": "mock",
                                  "fits": joints <= 71},
            "face_pair": {
                "r_hip": {"raw": right_raw, "clean": right_clean},
                "l_hip": {"raw": left_raw, "clean": left_clean},
                "source": "mock",
            },
            "canonical_glb": asset_name + ".glb",
            "cond": "cond.npy",
            "preview": "preview.png",
            "notes": [],
            "n_clips": 0,
        }
        try:
            with open(os.path.join(asset_dir, "summary.json"), "w", encoding="utf-8") as fh:
                json.dump(summary, fh, ensure_ascii=False, indent=2)
        except OSError as exc:
            self._error(500, "preprocess_failed", str(exc))
            return
        self._send_json(200, {"status": "ok", "summary": summary})

    def _handle_generate(self):
        req = self._read_json()
        rt = self.server.runtime
        job_id = str(req.get("jobId") or "")
        params = req.get("params") if isinstance(req.get("params"), dict) else {}
        asset_name = str(req.get("assetName") or "asset")
        prompt = str(req.get("prompt") or "")
        output_dir = str(req.get("outputDir") or "")
        fmt = str(params.get("format") or req.get("format") or "glb").strip().lower()
        try:
            reps = int(params.get("numRepetitions") or req.get("numRepetitions") or 1)
        except (TypeError, ValueError):
            reps = 1
        reps = max(1, min(4, reps))
        if not output_dir:
            self._error(400, "bad_request", "нужен outputDir")
            return
        try:
            os.makedirs(output_dir, exist_ok=True)
        except OSError as exc:
            self._error(500, "export_failed", str(exc))
            return
        if not os.path.isfile(TEMPLATE):
            self._error(500, "export_failed", "нет шаблона mock-animation.glb")
            return
        cfg = rt.snapshot_run()
        if rt.single_object:
            result = self._run_generate(job_id, asset_name, prompt, output_dir,
                                        fmt, reps, cfg, stream=False, rt=rt)
            self._send_json(500 if result.get("event") == "error" else 200, result)
            return
        self._start_stream()
        self._run_generate(job_id, asset_name, prompt, output_dir,
                           fmt, reps, cfg, stream=True, rt=rt)

    def _run_generate(self, job_id, asset_name, prompt, output_dir, fmt, reps,
                      cfg, stream, rt):
        job = {"cancelled": False}
        with rt.lock:
            rt.active[job_id] = job
        artifacts = []
        try:
            if cfg["fail"]:
                ev = {"event": "error", "code": cfg["fail_code"], "message": cfg["fail_message"]}
                if stream:
                    self._send_event(ev)
                return ev
            steps = max(1, int(cfg["steps"]))
            delay = max(0, int(cfg["delay_ms"])) / 1000.0
            if stream:
                self._send_event({"event": "progress", "stage": "sampling", "percent": 25})
            for i in range(1, steps + 1):
                if job["cancelled"]:
                    ev = {"event": "error", "code": "canceled", "message": "задание отменено"}
                    if stream:
                        self._send_event(ev)
                    return ev
                time.sleep(delay)
                if stream:
                    pct = 25 + int(45 * i / steps)
                    self._send_event({"event": "progress", "stage": "sampling", "percent": pct})
            if stream:
                self._send_event({"event": "progress", "stage": "animating", "percent": 85})
                time.sleep(delay)
            if job["cancelled"]:
                ev = {"event": "error", "code": "canceled", "message": "задание отменено"}
                if stream:
                    self._send_event(ev)
                return ev
            if not cfg["omit"]:
                need_fbx = "fbx" in fmt
                for rep in range(reps):
                    base = artifact_base(asset_name, prompt, rep, reps)
                    glb = os.path.join(output_dir, base + ".glb")
                    shutil.copyfile(TEMPLATE, glb)
                    artifacts.append({"name": base + ".glb", "format": "glb",
                                      "bytes": os.path.getsize(glb)})
                    if need_fbx:
                        fbx = os.path.join(output_dir, base + ".fbx")
                        write_fbx(fbx)
                        artifacts.append({"name": base + ".fbx", "format": "fbx",
                                          "bytes": os.path.getsize(fbx)})
                    png = os.path.join(output_dir, base + ".png")
                    write_png(png)
                    artifacts.append({"name": base + ".png", "format": "png",
                                      "bytes": os.path.getsize(png)})
            ev = {"event": "done", "artifacts": artifacts}
            if stream:
                self._send_event(ev)
            return ev
        finally:
            with rt.lock:
                rt.active.pop(job_id, None)


class Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


def main():
    ap = argparse.ArgumentParser(description="Mock unimate-engine (HTTP http_json, stdlib)")
    ap.add_argument("--port", type=int, default=int(os.environ.get("MOCK_UNIMATE_PORT", "18161")))
    ap.add_argument("--host", default=os.environ.get("MOCK_UNIMATE_HOST", "127.0.0.1"))
    ap.add_argument("--token", default=os.environ.get("MOCK_UNIMATE_TOKEN", ""))
    ap.add_argument("--delay-ms", type=int, default=int(os.environ.get("MOCK_UNIMATE_DELAY_MS", "120")))
    ap.add_argument("--steps", type=int, default=int(os.environ.get("MOCK_UNIMATE_STEPS", "3")))
    ap.add_argument("--single-object", action="store_true",
                    help="отвечать одним JSON-объектом вместо NDJSON")
    ap.add_argument("--no-lifecycle", action="store_true",
                    help="501 на /load и /unload")
    ap.add_argument("--no-cancel", action="store_true",
                    help="404 на /cancel (отмена только закрытием соединения)")
    args = ap.parse_args()
    server = Server((args.host, args.port), Handler)
    server.token = args.token
    server.runtime = Runtime(args)
    sys.stderr.write("mock-unimate-engine: listening on %s:%d token=%s\n"
                     % (args.host, args.port, "set" if args.token else "empty"))
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
