#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""server.py — HTTP-мост `unimate-engine`: http_json ↔ UniMate (Python).

ЧТО ДЕЛАЕТ. Принимает задания unimateworker по протоколу `http_json`
(docs/features/unimate.ru.md §4) и запускает три шага UniMate в окружении
движка (torch/CUDA/bpy):

  1. data_process.rig_preprocess (если cond.npy ещё нет; обычно риг размечен
     заранее через POST /preprocess);
  2. unimate.inference.sample (motions/*.npy);
  3. data_process.mesh_animation.animate_motion (GLB/FBX на каждый motion).

ЧЕГО НЕ ДЕЛАЕТ. Не загружает модель в долгоживущий процесс: каждый прогон —
подпроцесс, поэтому /load и /unload честно отвечают 501 lifecycle_unsupported.
Отмена — закрытое соединение или POST /cancel (мост убивает подпроцесс).
Промпт не логируется и не печатается (R761); он передаётся только UniMate
аргументом и заменяется на *** в хвостах ошибок.

ПРОТОКОЛ:
  GET  /health
  POST /preprocess  (расширение для rig_preprocess) {jobId?, assetDir, assetName,
                     inputPath?, annotation?, faceR?, faceL?, noReview}
  POST /generate    {jobId, model, assetDir, assetName, prompt, outputDir,
                     params:{numRepetitions, seed, cfgScale, format}}
  POST /cancel      {jobId}
  POST /load|/unload {model} → 501

ЗАПУСК:
  python server.py --port 18101 --repo-dir /opt/unimate \
      --runs-dir /weights --python python3 [--token secret]
"""
import argparse
import collections
import json
import os
import re
import shutil
import signal
import struct
import subprocess
import sys
import tempfile
import threading
import time
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

# ---------------------------------------------------------------------------
# Имена и служебные контейнеры (тот же алгоритм, что воркер/мок)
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


def write_png(path, w=160, h=90):
    """Fallback-превью, если у рига нет preview.png."""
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


# ---------------------------------------------------------------------------
# Управление заданием и подпроцессами
# ---------------------------------------------------------------------------


class Canceled(Exception):
    pass


class JobControl(object):
    def __init__(self, job_id):
        self.job_id = job_id
        self.lock = threading.Lock()
        self.cancelled = False
        self.proc = None

    def cancel(self):
        with self.lock:
            self.cancelled = True
            proc = self.proc
        _kill_process(proc)

    def set_proc(self, proc):
        with self.lock:
            self.proc = proc
            cancelled = self.cancelled
        if cancelled:
            _kill_process(proc)

    def clear_proc(self, proc):
        with self.lock:
            if self.proc is proc:
                self.proc = None

    def is_cancelled(self):
        with self.lock:
            return self.cancelled


def _kill_process(proc):
    if proc is None:
        return
    try:
        if proc.poll() is not None:
            return
    except OSError:
        return
    try:
        if os.name == "posix":
            os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        else:
            proc.kill()
    except OSError:
        try:
            proc.kill()
        except OSError:
            pass


class ProcessRunner(object):
    def __init__(self, server):
        self.server = server

    def run(self, job, cmd, cwd, env, on_tick=None):
        if job.is_cancelled():
            raise Canceled()
        kwargs = {"cwd": cwd, "env": env, "stdout": subprocess.PIPE,
                  "stderr": subprocess.PIPE, "text": True, "errors": "replace"}
        if os.name == "posix":
            kwargs["start_new_session"] = True
        proc = subprocess.Popen(cmd, **kwargs)
        job.set_proc(proc)
        out_tail = collections.deque(maxlen=80)
        err_tail = collections.deque(maxlen=80)

        def drain(stream, sink):
            try:
                for line in stream:
                    sink.append(line.rstrip("\r\n"))
            except (OSError, ValueError):
                pass
            finally:
                try:
                    stream.close()
                except OSError:
                    pass

        t_out = threading.Thread(target=drain, args=(proc.stdout, out_tail), daemon=True)
        t_err = threading.Thread(target=drain, args=(proc.stderr, err_tail), daemon=True)
        t_out.start()
        t_err.start()
        try:
            while proc.poll() is None:
                if job.is_cancelled():
                    _kill_process(proc)
                    break
                if on_tick is not None:
                    ok = on_tick()
                    if ok is False:
                        job.cancel()
                        _kill_process(proc)
                        break
                time.sleep(0.1)
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                _kill_process(proc)
                proc.wait(timeout=10)
        finally:
            job.clear_proc(proc)
            t_out.join(timeout=5)
            t_err.join(timeout=5)
        if job.is_cancelled():
            raise Canceled()
        return proc.returncode, "\n".join(out_tail), "\n".join(err_tail)


# ---------------------------------------------------------------------------
# Рантайм
# ---------------------------------------------------------------------------


class Bridge(object):
    def __init__(self, args):
        self.args = args
        self.token = args.token
        self.repo_dir = os.path.abspath(args.repo_dir)
        self.runs_dir = os.path.abspath(args.runs_dir)
        self.python = args.python
        self.work_root = os.path.abspath(args.work_dir)
        os.makedirs(self.work_root, exist_ok=True)
        self.jobs = {}
        self.jobs_lock = threading.Lock()
        self.runner = ProcessRunner(self)

    # --- модели и окружение ------------------------------------------------
    def resolve_model_dir(self, model):
        if not model or not re.match(r"^[A-Za-z0-9._-]+$", str(model)) or ".." in str(model):
            return None
        path = os.path.join(self.runs_dir, str(model))
        if not os.path.isdir(path):
            return None
        if not os.path.isfile(os.path.join(path, "config.json")):
            return None
        if not os.path.isfile(os.path.join(path, "dataset_stats.npy")):
            return None
        ckpt_dir = os.path.join(path, "checkpoints")
        if not (os.path.isdir(ckpt_dir) and any(f.endswith(".pt") for f in os.listdir(ckpt_dir))):
            return None
        return path

    def env(self):
        env = dict(os.environ)
        # UniMate запускается из корня репозитория; PYTHONPATH на всякий случай.
        env["PYTHONUNBUFFERED"] = "1"
        prev = env.get("PYTHONPATH", "")
        env["PYTHONPATH"] = self.repo_dir + (os.pathsep + prev if prev else "")
        return env

    def health(self):
        problems = []
        if not os.path.isdir(self.repo_dir):
            problems.append("repo_dir not found: " + self.repo_dir)
        if not os.path.isdir(self.runs_dir):
            problems.append("runs_dir not found: " + self.runs_dir)
        if problems:
            return 503, {"status": "unhealthy", "problems": problems,
                         "repoDir": self.repo_dir, "runsDir": self.runs_dir}
        return 200, {"status": "ok", "service": "unimate-engine",
                     "repoDir": self.repo_dir, "runsDir": self.runs_dir}

    # --- задания -----------------------------------------------------------
    def begin_job(self, job_id):
        job = JobControl(job_id)
        with self.jobs_lock:
            self.jobs[job_id] = job
        return job

    def end_job(self, job_id):
        with self.jobs_lock:
            self.jobs.pop(job_id, None)

    def cancel_job(self, job_id):
        with self.jobs_lock:
            job = self.jobs.get(job_id)
        if job is not None:
            job.cancel()
            return True
        return False

    def redact(self, text, prompt):
        if not text:
            return ""
        if prompt:
            text = text.replace(prompt, "***")
        lines = [ln for ln in text.splitlines() if ln.strip()]
        if not lines:
            return ""
        return lines[-1][:500]

    def preprocess_argv(self, asset_dir, asset_name, input_path, annotation,
                        face_r, face_l, no_review, overwrite):
        cmd = [self.python, "-m", "data_process.rig_preprocess", "run",
               "--input", input_path, "--output_dir", asset_dir]
        if annotation is not None:
            cmd += ["--annotation", annotation]
        elif no_review:
            cmd += ["--no_review"]
        if face_r:
            cmd += ["--face_r", face_r]
        if face_l:
            cmd += ["--face_l", face_l]
        if overwrite:
            cmd += ["--overwrite"]
        return cmd

    def _preprocess_files_exist(self, asset_dir, asset_name):
        return any(os.path.exists(os.path.join(asset_dir, p)) for p in (
            "cond.npy", "summary.json", asset_name + ".glb", "annotation.json"))

    def run_preprocess(self, job, req, asset_dir, asset_name, write_event=None):
        input_path = str(req.get("inputPath") or "")
        if not input_path:
            for ent in os.listdir(asset_dir):
                if ent.startswith("upload."):
                    input_path = os.path.join(asset_dir, ent)
                    break
        if not input_path or not os.path.isfile(input_path):
            raise RuntimeError("input rig not found")
        annotation_path = None
        tmp_annotation = None
        annotation = req.get("annotation")
        try:
            if annotation is not None:
                work = tempfile.mkdtemp(prefix="pre-", dir=self.work_root)
                tmp_annotation = os.path.join(work, "annotation.json")
                with open(tmp_annotation, "w", encoding="utf-8") as fh:
                    json.dump(annotation, fh, ensure_ascii=False, indent=2)
                annotation_path = tmp_annotation
            no_review = bool(req.get("noReview", True))
            argv = self.preprocess_argv(
                asset_dir, asset_name, input_path, annotation_path,
                str(req.get("faceR") or ""), str(req.get("faceL") or ""),
                no_review, self._preprocess_files_exist(asset_dir, asset_name))
            rc, out, err = self.runner.run(job, argv, self.repo_dir, self.env())
        finally:
            if tmp_annotation:
                shutil.rmtree(os.path.dirname(tmp_annotation), ignore_errors=True)
        if rc != 0:
            raise RuntimeError("rig_preprocess failed (exit %d): %s"
                               % (rc, self.redact(err or out or "", "")))
        summary_path = os.path.join(asset_dir, "summary.json")
        if not os.path.isfile(os.path.join(asset_dir, "cond.npy")):
            raise RuntimeError("rig_preprocess не создал cond.npy (нужно ли --review?)")
        summary = {}
        if os.path.isfile(summary_path):
            try:
                with open(summary_path, encoding="utf-8") as fh:
                    summary = json.load(fh)
            except (OSError, ValueError):
                summary = {}
        return summary

    # --- HTTP /preprocess ---------------------------------------------------
    def handle_preprocess(self, req):
        asset_dir = os.path.abspath(str(req.get("assetDir") or ""))
        asset_name = safe_name(req.get("assetName") or "") or "asset"
        if not os.path.isdir(asset_dir):
            return 400, {"error": {"code": "bad_request", "message": "нужен существующий assetDir"}}
        job_id = str(req.get("jobId") or "")
        job = self.begin_job(job_id) if job_id else JobControl(job_id or "preprocess")
        try:
            summary = self.run_preprocess(job, req, asset_dir, asset_name)
            return 200, {"status": "ok", "summary": summary}
        except Canceled:
            return 499, {"error": {"code": "canceled", "message": "preprocess отменён"}}
        except Exception as exc:  # noqa: BLE001
            return 500, {"error": {"code": "preprocess_failed",
                                   "message": self.redact(str(exc), "")}}
        finally:
            if job_id:
                self.end_job(job_id)

    # --- HTTP /generate -----------------------------------------------------
    def sample_progress(self, motions_dir, reps, stream):
        state = {"last_count": 0}

        def on_tick():
            count = 0
            if os.path.isdir(motions_dir):
                count = len([f for f in os.listdir(motions_dir)
                             if f.endswith(".npy") and "-gt_" not in f])
            if count != state["last_count"]:
                state["last_count"] = count
                pct = 30 + int(40 * min(count, max(1, reps)) / max(1, reps))
                return self.emit(stream, {"event": "progress", "stage": "sampling", "percent": pct})
            return True
        return on_tick

    def emit(self, stream, obj):
        if not stream:
            return True
        try:
            stream.send_event(obj)
            return True
        except OSError:
            return False

    def _workdir(self, job_id):
        safe = re.sub(r"[^A-Za-z0-9._-]+", "_", job_id or "job")
        return tempfile.mkdtemp(prefix="unimate-" + safe + "-", dir=self.work_root)

    def handle_generate(self, req, stream_ctx):
        rt = self
        job_id = str(req.get("jobId") or "")
        model = str(req.get("model") or "")
        asset_dir = os.path.abspath(str(req.get("assetDir") or ""))
        asset_name = safe_name(req.get("assetName") or "") or "asset"
        prompt = str(req.get("prompt") or "")
        output_dir = os.path.abspath(str(req.get("outputDir") or ""))
        params = req.get("params") if isinstance(req.get("params"), dict) else {}
        fmt = str(params.get("format") or req.get("format") or "glb").lower()
        try:
            reps = int(params.get("numRepetitions") or 1)
        except (TypeError, ValueError):
            reps = 1
        reps = max(1, min(4, reps))
        try:
            seed = int(params.get("seed") if params.get("seed") is not None
                       else req.get("seed", 0))
        except (TypeError, ValueError):
            seed = 0
        try:
            cfg_scale = float(params.get("cfgScale") if params.get("cfgScale") is not None
                              else req.get("cfgScale", 3.0))
        except (TypeError, ValueError):
            cfg_scale = 3.0
        if fmt not in ("glb", "glb+fbx"):
            return self.stream_error(stream_ctx, "bad_format", "формат должен быть glb или glb+fbx")
        exp_dir = self.resolve_model_dir(model)
        if exp_dir is None:
            return self.stream_error(stream_ctx, "model_not_installed",
                                     "модель %s не установлена в %s" % (model, self.runs_dir))
        if not os.path.isdir(output_dir):
            try:
                os.makedirs(output_dir, exist_ok=True)
            except OSError as exc:
                return self.stream_error(stream_ctx, "export_failed", str(exc))
        canonical_glb = os.path.join(asset_dir, asset_name + ".glb")
        cond_path = os.path.join(asset_dir, "cond.npy")

        job = self.begin_job(job_id)
        work = self._workdir(job_id)
        try:
            # Шаг 1 плана §6: если cond.npy нет — идемпотентно готовим риг.
            if not os.path.isfile(cond_path) or not os.path.isfile(canonical_glb):
                self.emit(stream_ctx, {"event": "progress", "stage": "preprocess", "percent": 5})
                try:
                    self.run_preprocess(job, {
                        "assetDir": asset_dir, "assetName": asset_name, "noReview": True,
                    }, asset_dir, asset_name)
                except Canceled:
                    raise
                except Exception as exc:  # noqa: BLE001
                    raise EngineFailure("preprocess_failed", self.redact(str(exc), prompt))
            if not os.path.isfile(cond_path):
                raise EngineFailure("preprocess_failed", "в assetDir нет cond.npy")
            if not os.path.isfile(canonical_glb):
                raise EngineFailure("preprocess_failed",
                                    "канонический %s.glb не найден в assetDir" % asset_name)
            self.emit(stream_ctx, {"event": "progress", "stage": "sampling", "percent": 30})
            motions_dir = os.path.join(work, "samples", "motions")
            argv = [self.python, "-m", "unimate.inference.sample",
                    "--exp_dir", exp_dir, "--asset", asset_dir,
                    "--prompt", prompt, "--num_repetitions", str(reps),
                    "--output_dir", os.path.join(work, "samples"),
                    "--batch_size", "1", "--seed", str(seed),
                    "--cfg_scale", str(cfg_scale)]
            rc, out, err = self.runner.run(
                job, argv, self.repo_dir, self.env(),
                on_tick=self.sample_progress(motions_dir, reps, stream_ctx))
            if rc != 0:
                code = "cuda_oom" if _looks_oom(err + "\n" + out) else "sampling_failed"
                raise EngineFailure(code, "sampling failed (exit %d): %s"
                                    % (rc, self.redact(err or out, prompt)))
            motions = []
            if os.path.isdir(motions_dir):
                motions = sorted(f for f in os.listdir(motions_dir)
                                 if f.endswith(".npy") and "-gt_" not in f)
            if not motions:
                raise EngineFailure("sampling_failed", "sampler не создал motions/*.npy")
            self.emit(stream_ctx, {"event": "progress", "stage": "animating", "percent": 75})
            artifacts = []
            total = len(motions)
            for idx, npy_name in enumerate(motions):
                if job.is_cancelled():
                    raise Canceled()
                m = re.search(r"-rep_(\d+)-", npy_name)
                rep = int(m.group(1)) if m else idx
                base = artifact_base(asset_name, prompt, rep, reps)
                anim_tmp = os.path.join(work, "anim-%d" % idx)
                os.makedirs(anim_tmp, exist_ok=True)
                npy_path = os.path.join(motions_dir, npy_name)
                argv = [self.python, "-m", "data_process.mesh_animation.animate_motion",
                        "--dataset_type", "general",
                        "--anim_path", npy_path,
                        "--char_path", canonical_glb,
                        "--cond_path", cond_path,
                        "--output_dir", anim_tmp]
                rc, out, err = self.runner.run(job, argv, self.repo_dir, self.env())
                if rc != 0:
                    raise EngineFailure("export_failed", "animate_motion failed (exit %d): %s"
                                        % (rc, self.redact(err or out, prompt)))
                stem = os.path.splitext(npy_name)[0]
                src_glb = os.path.join(anim_tmp, stem + ".glb")
                src_fbx = os.path.join(anim_tmp, stem + ".fbx")
                if not os.path.isfile(src_glb):
                    raise EngineFailure("export_failed", "animate_motion не создал GLB")
                dst_glb = os.path.join(output_dir, base + ".glb")
                shutil.copyfile(src_glb, dst_glb)
                artifacts.append({"name": base + ".glb", "format": "glb",
                                  "bytes": os.path.getsize(dst_glb)})
                if fmt == "glb+fbx":
                    if not os.path.isfile(src_fbx):
                        raise EngineFailure("export_failed", "animate_motion не создал FBX")
                    dst_fbx = os.path.join(output_dir, base + ".fbx")
                    shutil.copyfile(src_fbx, dst_fbx)
                    artifacts.append({"name": base + ".fbx", "format": "fbx",
                                      "bytes": os.path.getsize(dst_fbx)})
                dst_png = os.path.join(output_dir, base + ".png")
                preview = os.path.join(asset_dir, "preview.png")
                if os.path.isfile(preview):
                    shutil.copyfile(preview, dst_png)
                else:
                    write_png(dst_png)
                artifacts.append({"name": base + ".png", "format": "png",
                                  "bytes": os.path.getsize(dst_png)})
                self.emit(stream_ctx, {"event": "progress", "stage": "animating",
                                       "percent": 75 + int(20 * (idx + 1) / total)})
            self.emit(stream_ctx, {"event": "done", "artifacts": artifacts})
        except Canceled:
            self.emit(stream_ctx, {"event": "error", "code": "canceled",
                                   "message": "задание отменено"})
        except EngineFailure as exc:
            self.emit(stream_ctx, {"event": "error", "code": exc.code, "message": exc.message})
        except Exception as exc:  # noqa: BLE001
            self.emit(stream_ctx, {"event": "error", "code": "sampling_failed",
                                   "message": self.redact(str(exc), prompt)})
        finally:
            shutil.rmtree(work, ignore_errors=True)
            self.end_job(job_id)

    def stream_error(self, stream_ctx, code, message):
        self.emit(stream_ctx, {"event": "error", "code": code, "message": message})


class EngineFailure(Exception):
    def __init__(self, code, message):
        super(EngineFailure, self).__init__(message)
        self.code = code
        self.message = message


def _looks_oom(text):
    low = (text or "").lower()
    return ("cuda out of memory" in low or "outofmemoryerror" in low
            or "cudaerrormemoryallocation" in low or "cuda error: out of memory" in low)


# ---------------------------------------------------------------------------
# HTTP
# ---------------------------------------------------------------------------


class StreamCtx(object):
    def __init__(self, handler):
        self.handler = handler

    def send_event(self, obj):
        line = json.dumps(obj, ensure_ascii=False) + "\n"
        self.handler.wfile.write(line.encode("utf-8"))
        self.handler.wfile.flush()


class Handler(BaseHTTPRequestHandler):
    server_version = "unimate-bridge/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        sys.stderr.write("unimate-bridge: " + (fmt % args) + "\n")

    def _auth_ok(self):
        if not self.server.bridge.token:
            return True
        return self.headers.get("X-API-Token") == self.server.bridge.token

    def _read_json(self, limit=1 << 20):
        try:
            length = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            length = 0
        if length <= 0:
            return {}
        raw = self.rfile.read(min(length, limit))
        try:
            return json.loads(raw.decode("utf-8"))
        except ValueError:
            return None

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

    def _start_stream(self):
        self.send_response(200)
        self.send_header("Content-Type", "application/x-ndjson; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Connection", "close")
        self.end_headers()
        self.close_connection = True

    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/health":
            status, payload = self.server.bridge.health()
            self._send_json(status, payload)
            return
        if not self._auth_ok():
            self._send_json(401, {"error": {"code": "unauthorized", "message": "нужен X-API-Token"}})
            return
        self._send_json(404, {"error": {"code": "not_found", "message": "неизвестный путь"}})

    def do_POST(self):
        path = self.path.split("?", 1)[0]
        if not self._auth_ok():
            self._send_json(401, {"error": {"code": "unauthorized", "message": "нужен X-API-Token"}})
            return
        if path in ("/load", "/unload"):
            self._send_json(501, {"error": {
                "code": "lifecycle_unsupported",
                "message": "мост грузит чекпойнт на каждый прогон и не держит модель в VRAM"}})
            return
        if path == "/cancel":
            req = self._read_json() or {}
            job_id = str(req.get("jobId") or "")
            self._send_json(200, {"status": "ok", "jobId": job_id,
                                  "cancelled": self.server.bridge.cancel_job(job_id)})
            return
        if path == "/preprocess":
            req = self._read_json()
            if req is None:
                self._send_json(400, {"error": {"code": "bad_json", "message": "тело не JSON"}})
                return
            status, payload = self.server.bridge.handle_preprocess(req)
            self._send_json(status, payload)
            return
        if path == "/generate":
            req = self._read_json()
            if req is None:
                self._send_json(400, {"error": {"code": "bad_json", "message": "тело не JSON"}})
                return
            self._start_stream()
            self.server.bridge.handle_generate(req, StreamCtx(self))
            return
        self._send_json(404, {"error": {"code": "not_found", "message": "неизвестный путь"}})


class Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


def main():
    ap = argparse.ArgumentParser(description="UniMate bridge: http_json ↔ UniMate")
    ap.add_argument("--host", default=os.environ.get("UNIMATE_BRIDGE_HOST", "0.0.0.0"))
    ap.add_argument("--port", type=int, default=int(os.environ.get("UNIMATE_BRIDGE_PORT", "18101")))
    ap.add_argument("--token", default=os.environ.get("UNIMATE_ENGINE_TOKEN", ""))
    ap.add_argument("--repo-dir", default=os.environ.get("UNIMATE_REPO_DIR", "/opt/unimate"))
    ap.add_argument("--runs-dir", default=os.environ.get("UNIMATE_RUNS_DIR", "/weights"))
    ap.add_argument("--python", default=os.environ.get("UNIMATE_PYTHON", sys.executable))
    ap.add_argument("--work-dir", default=os.environ.get("UNIMATE_WORK_DIR", "/tmp/unimate-bridge"))
    args = ap.parse_args()
    server = Server((args.host, args.port), Handler)
    server.bridge = Bridge(args)
    sys.stderr.write("unimate-bridge: listening on %s:%d repo=%s runs=%s\n"
                     % (args.host, args.port, args.repo_dir, args.runs_dir))
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
