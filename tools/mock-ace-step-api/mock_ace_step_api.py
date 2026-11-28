#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""mock_ace_step_api.py — фейковый REST API ACE-Step 1.5 для проверок без GPU.

ЗАЧЕМ. Мост (`tools/ace-step-bridge/bridge.py`) переводит наш протокол в API
ACE-Step; чтобы проверить этот перевод, нужен апстрим, который отвечает РОВНО по
контракту ACE-Step (`docs/en/API.md`: /release_task → /query_result → /v1/audio),
но не требует ни torch, ни весов, ни карты. Этот файл — такой апстрим.

ЧТО РЕАЛИЗОВАНО (то, что реально использует мост):

    GET  /health                    → конверт {data,code,error}
    GET  /v1/models                 → список DiT-моделей
    GET  /v1/stats                  → avg_job_seconds (мост строит по нему оценку прогресса)
    POST /release_task              → {task_id, status, queue_position}
    POST /query_result              → status 0/1/2; result — JSON-СТРОКА со списком файлов
    GET  /v1/audio?path=...         → байты «аудио»
    POST /v1/init                   → переключение модели (мост зовёт его на /load)
    POST /mode                      → инъекция для проверки: delayMs/failNext
    GET  /last_request              → тело последнего /release_task

ПОЧЕМУ /last_request. Главная проверка моста — ПЕРЕВОД полей: наш `format=wav`
должен стать `audio_format=wav`, `steps` → `inference_steps`, `durationSec` →
`audio_duration`, `seed` → `use_random_seed=false`+`seed`. Без этого эндпоинта
тест проверял бы только «файл появился», то есть не проверял бы перевод вовсе.

АУДИО — НЕ НАСТОЯЩЕЕ, НО С ПРАВИЛЬНОЙ МАГИЕЙ: wav → RIFF-шапка + тишина,
flac → «fLaC», mp3 → «ID3». Воркер проверяет существование файла и размер, а
smoke-скрипт — магию; для контракта этого достаточно.

ЗАПУСК:

    python tools/mock-ace-step-api/mock_ace_step_api.py --port 18190 --api-key secret
"""

import argparse
import json
import os
import struct
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

# Магия форматов: ровно та, которую проверяют smoke-скрипты за артефакт.
MAGIC = {"wav": b"RIFF", "flac": b"fLaC", "mp3": b"ID3"}


def make_audio(fmt):
    """Файл нужного формата: для wav — валидный RIFF, для остальных — магия+запас."""
    ext = "wav" if fmt in ("", "wav", "audio", "wav32") else fmt
    if ext == "wav":
        sample_rate, seconds = 44100, 1
        data_size = sample_rate * seconds * 2
        header = struct.pack("<4sI4s4sIHHIIHH4sI",
                             b"RIFF", 36 + data_size, b"WAVE",
                             b"fmt ", 16, 1, 1, sample_rate, sample_rate * 2, 2, 16,
                             b"data", data_size)
        return bytes(header) + b"\x00" * data_size
    magic = MAGIC.get(ext, b"????")
    return magic + b"\x00" * 4096


class State(object):
    def __init__(self, delay_ms, fail_next=False):
        self.lock = threading.Lock()
        self.tasks = {}
        self.delay_ms = delay_ms
        self.fail_next = fail_next
        # drop_polls_next: сколько ближайших ОПРОСОВ оборвать без ответа. Нужно,
        # чтобы воспроизвести живую транзиентную ошибку моста: апстрим занят
        # генерацией и не принимает соединение (2026-11-28, настоящий ACE-Step:
        # «upstream_unreachable: Network is unreachable» на 90-й секунде
        # успешного прогона, WAV готов через 20 с).
        self.drop_polls_next = 0
        self.last_request = None
        self.models = ["acestep-v15-turbo"]

    def next_fail(self):
        with self.lock:
            fail = self.fail_next
            self.fail_next = False
            return fail


class Handler(BaseHTTPRequestHandler):
    server_version = "mock-ace-step-api/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        sys.stderr.write("mock-ace-step-api: " + (fmt % args) + "\n")

    # --- утилиты ---------------------------------------------------------
    def _auth_ok(self):
        if not self.server.api_key:
            return True
        auth = self.headers.get("Authorization") or ""
        if auth.lower().startswith("bearer "):
            return auth[7:] == self.server.api_key
        return False

    def _read_json(self):
        try:
            length = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            length = 0
        if length <= 0:
            return {}
        return json.loads(self.rfile.read(min(length, 1 << 20)).decode("utf-8"))

    def _ok(self, data, status=200):
        body = json.dumps({"data": data, "code": 200, "error": None,
                           "timestamp": int(time.time() * 1000), "extra": None},
                          ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _err(self, status, message):
        body = json.dumps({"data": None, "code": status, "error": message,
                           "timestamp": int(time.time() * 1000), "extra": None},
                          ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    # --- GET -------------------------------------------------------------
    def do_GET(self):
        parsed = urlparse(self.path)
        path = parsed.path
        if path == "/health":
            # Конверт и без ключа: healthcheck не должен зависеть от секрета.
            self._ok({"status": "ok", "service": "ACE-Step API", "version": "1.0"})
            return
        if not self._auth_ok():
            self._err(401, "unauthorized")
            return
        if path == "/v1/models":
            self._ok({"models": [{"name": m, "is_default": i == 0}
                                 for i, m in enumerate(self.server.state.models)],
                      "default_model": self.server.state.models[0]})
            return
        if path == "/v1/stats":
            with self.server.state.lock:
                total = len(self.server.state.tasks)
                done = sum(1 for t in self.server.state.tasks.values() if t["status"] != 0)
            self._ok({"jobs": {"total": total, "queued": total - done, "running": 0,
                               "succeeded": done, "failed": 0},
                      "queue_size": max(0, total - done), "queue_maxsize": 200,
                      "avg_job_seconds": max(0.05, self.server.state.delay_ms / 1000.0 * 2)})
            return
        if path == "/v1/audio":
            qs = parse_qs(parsed.query)
            target = (qs.get("path") or [""])[0]
            self._serve_audio(target)
            return
        if path == "/last_request":
            self._ok(self.server.state.last_request)
            return
        self._err(404, "unknown path " + path)

    def _serve_audio(self, path):
        # Путь — как у настоящего API: ссылка на файл в его tmp. Здесь файл уже
        # сгенерирован при завершении задачи и лежит в памяти процесса.
        with self.server.state.lock:
            blob = self.server.audio_files.get(path)
        if blob is None:
            self._err(404, "no such audio %r" % path)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/octet-stream")
        self.send_header("Content-Length", str(len(blob)))
        self.end_headers()
        self.wfile.write(blob)

    # --- POST ------------------------------------------------------------
    def do_POST(self):
        path = urlparse(self.path).path
        if not self._auth_ok():
            self._err(401, "unauthorized")
            return
        try:
            body = self._read_json()
        except ValueError as exc:
            self._err(400, "bad json: %s" % exc)
            return

        if path == "/release_task":
            self._release_task(body)
        elif path == "/query_result":
            self._query_result(body)
        elif path == "/v1/init":
            model = str(body.get("model") or "")
            if model and model not in self.server.state.models:
                self.server.state.models.append(model)
            self._ok({"message": "Model initialization completed", "slot": 1,
                      "loaded_model": model or self.server.state.models[0],
                      "models": [{"name": m, "is_default": i == 0, "is_loaded": True}
                                 for i, m in enumerate(self.server.state.models)]})
        elif path == "/mode":
            st = self.server.state
            with st.lock:
                if "delayMs" in body and body["delayMs"] is not None:
                    st.delay_ms = max(0, int(body["delayMs"]))
                if body.get("failNext") is not None:
                    st.fail_next = bool(body["failNext"])
                if body.get("dropPollsNext") is not None:
                    st.drop_polls_next = max(0, int(body["dropPollsNext"]))
            self._ok({"status": "ok"})
        else:
            self._err(404, "unknown path " + path)

    def _release_task(self, body):
        st = self.server.state
        task_id = str(uuid.uuid4())
        fmt = str(body.get("audio_format") or "mp3").lower()
        fail = st.next_fail()
        with st.lock:
            st.last_request = body
            st.tasks[task_id] = {
                "created": time.time(),
                "delay": max(0.0, st.delay_ms / 1000.0),
                "fail": fail,
                "format": fmt,
                "prompt": body.get("prompt") or "",
                "model": body.get("model") or st.models[0],
                "seed": body.get("seed"),
            }
        self._ok({"task_id": task_id, "status": "queued", "queue_position": 1})

    def _query_result(self, body):
        st = self.server.state
        with st.lock:
            drop = st.drop_polls_next > 0
            if drop:
                st.drop_polls_next -= 1
        if drop:
            # Обрыв БЕЗ ответа: клиент получит RemoteDisconnected — ровно то, что
            # видел мост на живом стенде (upstream_unreachable). Задача при этом
            # жива: следующий опрос ответит нормально.
            self.close_connection = True
            return
        ids = body.get("task_id_list") or []
        if isinstance(ids, str):
            try:
                ids = json.loads(ids)
            except ValueError:
                ids = [ids]
        st = self.server.state
        out = []
        for task_id in ids:
            with st.lock:
                task = st.tasks.get(str(task_id))
            if task is None:
                out.append({"task_id": task_id, "status": 2,
                            "result": json.dumps([{"status": 2,
                                                   "error": "task not found"}])})
                continue
            elapsed = time.time() - task["created"]
            if elapsed < task["delay"]:
                out.append({"task_id": task_id, "status": 0, "result": "[]"})
                continue
            if task["fail"]:
                out.append({"task_id": task_id, "status": 2,
                            "result": json.dumps([{"status": 2,
                                                   "error": "CUDA out of memory (инъекция)"}])})
                continue
            # Успех: файл лежит «во временном каталоге апстрима», отдаётся
            # ссылкой, как у настоящего API (§5.3).
            audio_path = "/tmp/api_audio/%s.%s" % (task_id, task["format"])
            if audio_path not in self.server.audio_files:
                self.server.audio_files[audio_path] = make_audio(task["format"])
            entry = {
                "file": "/v1/audio?path=" + audio_path.replace("/", "%2F"),
                "wave": "",
                "status": 1,
                "create_time": int(task["created"]),
                "prompt": task["prompt"],
                "metas": {"bpm": 120, "duration": 30, "keyscale": "C Major",
                          "timesignature": "4"},
                "seed_value": str(task["seed"] if task["seed"] is not None else 0),
                "dit_model": task["model"],
            }
            out.append({"task_id": task_id, "status": 1,
                        "result": json.dumps([entry], ensure_ascii=False)})
        self._ok(out)


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, handler, state, api_key):
        ThreadingHTTPServer.__init__(self, addr, handler)
        self.state = state
        self.api_key = api_key
        self.audio_files = {}


def main(argv=None):
    ap = argparse.ArgumentParser(description="фейковый REST API ACE-Step 1.5")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=18190)
    ap.add_argument("--api-key", default=os.environ.get("ACESTEP_API_KEY") or "")
    ap.add_argument("--delay-ms", type=int, default=300,
                    help="сколько «длится» задача (для прогресса и отмены)")
    ap.add_argument("--fail-next", action="store_true", help="первая задача → status=2")
    args = ap.parse_args(argv)

    state = State(args.delay_ms, fail_next=args.fail_next)
    srv = Server((args.host, args.port), Handler, state, args.api_key)
    sys.stderr.write("mock-ace-step-api: http://%s:%d delay=%dms\n"
                     % (args.host, args.port, args.delay_ms))
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
