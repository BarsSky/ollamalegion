#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""mock_media_engine.py — ACE-Step-совместимый движок медиа-генерации для проверок.

ЗАЧЕМ ОН. Настоящий ACE-Step 1.5 — это torch + CUDA + 6–10 ГБ весов: образ
собирается отдельно (план §3.5), а сам контракт «воркер → движок по HTTP» нужен
раньше и на любой машине. Этот файл — ВТОРАЯ (после Go-эталона
`cmd/mediaengine-fake`) реализация того же протокола
`docs/features/media-engines.ru.md` §4, но:

  * на Python и на стандартной библиотеке — ровно то окружение, в котором будет
    жить настоящий адаптер ACE-Step (python3 + FastAPI/Gradio-обвязка);
  * отвечает ОДНИМ JSON-объектом, а не потоком NDJSON: по §4.2 движку на
    FastAPI/Gradio не нужно уметь поток. Go-эталон этот путь НЕ проверяет —
    ему и посвящён сквозной сценарий;
  * умеет честно сказать «жизненным циклом не управляю» (501 на /load|/unload,
    §4.4) и «отменять в полёте не умею» (404 на /cancel);
  * пишет настоящие WAV (RIFF) и GLB (glTF), поэтому клиент получает файл того
    формата, который обещан в карточке задания.

ЧЕГО ОН НЕ ДЕЛАЕТ: не считает музыку и не строит меш. Здесь проверяется не
качество генерации, а контракт: выбор движка/модели по формату, прогресс,
артефакт на диске, отказ, отмена, коды 400/401/501.

ЗАПУСК (Docker не нужен, GPU не нужен):

    python tools/mock-media-engine/mock_media_engine.py --port 18098 \\
        --token secret --single-object --no-lifecycle

ЭНДПОИНТЫ (совместимы с §4; префикс не обязателен, пути ровно такие):

    GET  /health          → {"status":"ok"}
    GET  /capabilities    → модели, форматы, лимиты (ACE-Step-совместимая форма)
    POST /generate        → один JSON-объект (или NDJSON при --stream)
    POST /cancel          → 200 (или 404 при --no-cancel)
    POST /load, /unload   → 200 (или 501 при --no-lifecycle)
    POST /mode            → инъекция отказа/режима для сквозной проверки

ИНЪЕКЦИЯ (POST /mode), как у Go-эталона — один процесс проверяет и успех, и
отказ, и отмену:

    {"failNext": true, "failCode": "cuda_oom", "failMessage": "CUDA out of memory"}
    {"omitArtifacts": true}          # done без артефактов (воркер обязан failed)
    {"stream": true, "delayMs": 150, "steps": 100}   # долгий прогон для отмены

Авторизация: заголовок X-API-Token (пустой --token = без проверки).
"""

import argparse
import json
import os
import struct
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

# ---------------------------------------------------------------------------
# Состояние процесса: задержка шага, число шагов, разовая инъекция отказа и
# «режим ответа» (один объект / поток). Меняется через POST /mode, поэтому
# один запущенный движок проверяет несколько сценариев подряд.
# ---------------------------------------------------------------------------


class EngineState(object):
    def __init__(self, delay_ms, steps, stream, no_lifecycle, no_cancel):
        self._lock = threading.Lock()
        self.delay_ms = delay_ms
        self.steps = steps
        self.stream = stream
        self.omit_artifacts = False
        self.fail_next = False
        self.fail_code = "engine_failed"
        self.fail_message = "инъекция отказа (--fail-next)"
        self.no_lifecycle = no_lifecycle
        self.no_cancel = no_cancel
        self.runs = 0

    def snapshot(self):
        """Снять текущие настройки и СБРОСИТЬ разовую инъекцию отказа."""
        with self._lock:
            cfg = {
                "delay_ms": self.delay_ms,
                "steps": self.steps,
                "stream": self.stream,
                "omit_artifacts": self.omit_artifacts,
                "fail": self.fail_next,
                "fail_code": self.fail_code,
                "fail_message": self.fail_message,
            }
            self.fail_next = False
            self.runs += 1
            return cfg

    def update(self, req):
        with self._lock:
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
            if "stream" in req and req["stream"] is not None:
                self.stream = bool(req["stream"])
            if "omitArtifacts" in req and req["omitArtifacts"] is not None:
                self.omit_artifacts = bool(req["omitArtifacts"])


# ---------------------------------------------------------------------------
# Артефакты: настоящие контейнеры файлов. Содержимое не важно, важна магия и
# размер — именно их проверяют smoke-скрипты и клиент.
# ---------------------------------------------------------------------------


def write_wav(path, seconds=1, sample_rate=44100):
    """Валидный WAV: 44-байтная шапка + секунда тишины (mono, 16 бит)."""
    data_size = sample_rate * seconds * 2
    header = struct.pack(
        "<4sI4s4sIHHIIHH4sI",
        b"RIFF", 36 + data_size, b"WAVE",
        b"fmt ", 16, 1, 1, sample_rate, sample_rate * 2, 2, 16,
        b"data", data_size,
    )
    with open(path, "wb") as fh:
        fh.write(header)
        fh.write(b"\x00" * data_size)
    return os.path.getsize(path)


def write_glb(path):
    """Минимальный валидный GLB: magic "glTF", версия 2, один JSON-чанк."""
    js = json.dumps({
        "asset": {"version": "2.0", "generator": "mock-media-engine"},
        "scene": 0, "scenes": [{"nodes": []}], "nodes": [],
    }).encode("utf-8")
    if len(js) % 4:
        js += b" " * (4 - len(js) % 4)
    total = 12 + 8 + len(js)
    with open(path, "wb") as fh:
        fh.write(struct.pack("<III", 0x46546C67, 2, total))
        fh.write(struct.pack("<II", len(js), 0x4E4F534A))
        fh.write(js)
    return os.path.getsize(path)


# ---------------------------------------------------------------------------
# HTTP-поверхность.
# ---------------------------------------------------------------------------


class Handler(BaseHTTPRequestHandler):
    server_version = "mock-media-engine/1.0"
    protocol_version = "HTTP/1.1"

    # --- служебное ---------------------------------------------------------
    def log_message(self, fmt, *args):
        # Пишем в stderr, а не в stdout: stdout smoke-скрипт пишет в свой лог, и
        # строка на каждый запрос там только мешает (как у Go-эталона).
        sys.stderr.write("mock-media-engine: " + (fmt % args) + "\n")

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
        if length > limit:
            length = limit
        raw = self.rfile.read(length)
        if not raw:
            return {}
        return json.loads(raw.decode("utf-8"))

    def _send_json(self, status, payload):
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _unauthorized(self):
        self._send_json(401, {"error": "unauthorized"})

    # --- GET ---------------------------------------------------------------
    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/health":
            # /health без токена: healthcheck не должен зависеть от секрета
            # (тот же принцип, что у воркера и Go-эталона).
            self._send_json(200, {"status": "ok", "service": "mock-media-engine"})
            return
        if not self._auth_ok():
            self._unauthorized()
            return
        if path == "/capabilities":
            self._send_json(200, {
                # ACE-Step-совместимая форма: имя движка, модели, форматы,
                # лимиты. Поля совпадают с §4.2/§6 документации.
                "engines": [{
                    "name": "mock-ace-step",
                    "status": "ready",
                    "models": [{
                        "name": "mock-ace-turbo", "formats": ["wav"],
                        "maxDurationSec": 600,
                    }],
                }],
                "formats": {"audio": ["wav"], "mesh": ["glb"]},
                "limits": {"maxDurationSec": 600, "cancelGenerating": True},
                "cancelGenerating": True,
                "runs": self.server.state.runs,
            })
            return
        self._send_json(404, {"error": "unknown path", "path": path})

    # --- POST --------------------------------------------------------------
    def do_POST(self):
        path = self.path.split("?", 1)[0]
        if not self._auth_ok():
            self._unauthorized()
            return
        try:
            body = self._read_json()
        except Exception as exc:  # noqa: BLE001 — клиент прислал мусор
            self._send_json(400, {"error": "bad json: %s" % exc})
            return

        if path == "/generate":
            self._generate(body)
        elif path == "/cancel":
            if self.server.state.no_cancel:
                # §4.3: движок, который не умеет отменять, честно отвечает 404.
                # Настоящая отмена — закрытое соединение, воркер его и закрывает.
                self._send_json(404, {"error": "cancel unsupported"})
                return
            self._send_json(200, {"status": "ok"})
        elif path in ("/load", "/unload"):
            if self.server.state.no_lifecycle:
                # §4.4: 501 = «жизненным циклом не управляю»; воркер отвечает
                # своему клиенту 501 lifecycle_unsupported и не врёт «загружено».
                self._send_json(501, {"error": "lifecycle unsupported"})
                return
            self._send_json(200, {"status": "ok", "model": body.get("model", "")})
        elif path == "/mode":
            try:
                self.server.state.update(body)
            except (TypeError, ValueError) as exc:
                self._send_json(400, {"error": "bad mode: %s" % exc})
                return
            self._send_json(200, {"status": "ok"})
        else:
            self._send_json(404, {"error": "unknown path", "path": path})

    # --- генерация ---------------------------------------------------------
    def _generate(self, req):
        job_id = str(req.get("jobId") or "")
        output_dir = req.get("outputDir") or ""
        fmt = str(req.get("format") or "wav").lower()
        if not output_dir:
            # Контракт §4.2: без outputDir движок не знает, куда писать файл.
            self._send_json(400, {"error": "outputDir обязателен"})
            return
        cfg = self.server.state.snapshot()
        steps = int(req.get("steps") or 0) or cfg["steps"] or 4

        # Формат проверяем ДО прогресса: обещать 3 шага, а потом отказать —
        # значит заставить клиента ждать впустую (тот же порядок, что в Go-эталоне).
        if fmt in ("", "wav", "audio"):
            fmt, name, writer = "wav", "output.wav", write_wav
        elif fmt in ("glb", "mesh", "3d"):
            fmt, name, writer = "glb", "output.glb", write_glb
        else:
            # Формат — не ошибка HTTP: §4.2 говорит, что движок сообщает об
            # отказе событием error в 200-ответе. Один объект допустим и в
            # потоковом режиме (воркер разбирает по полю event).
            self._send_json(200, {"event": "error", "code": "bad_format",
                                  "message": "мок пишет wav|glb, запрошен %s" % fmt})
            return

        stream = bool(cfg["stream"])
        if stream:
            self.send_response(200)
            self.send_header("Content-Type", "application/x-ndjson")
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()

        def emit(obj):
            """Событие в поток (NDJSON) или в накопитель (один объект)."""
            if not stream:
                collected.append(obj)
                return True
            line = json.dumps(obj, ensure_ascii=False).encode("utf-8")
            try:
                self.wfile.write(("%x\r\n" % (len(line) + 1)).encode("ascii"))
                self.wfile.write(line + b"\n")
                self.wfile.write(b"\r\n")
                self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError):
                # Клиент ушёл — это отмена (§4.3): молча выходим и НИЧЕГО не
                # пишем на диск, иначе отменённое задание считалось бы готовым.
                return False
            return True

        collected = []
        for i in range(1, steps + 1):
            if cfg["delay_ms"]:
                time.sleep(cfg["delay_ms"] / 1000.0)
            if not emit({"event": "progress", "percent": int(i * 100 / steps),
                         "stage": "diffusion", "jobId": job_id}):
                return

        if cfg["fail"]:
            if not emit({"event": "error", "code": cfg["fail_code"],
                         "message": cfg["fail_message"], "jobId": job_id}):
                return
            self._finish(cfg, collected)
            return

        if cfg["omit_artifacts"]:
            # Инъекция «движок сказал done, но файла нет»: воркер обязан
            # ответить failed, а не отдать клиенту пустой артефакт.
            emit({"event": "done", "artifacts": [], "jobId": job_id})
            self._finish(cfg, collected)
            return

        try:
            os.makedirs(output_dir, exist_ok=True)
            size = writer(os.path.join(output_dir, name))
        except OSError as exc:
            emit({"event": "error", "code": "artifact_write", "message": str(exc)})
            self._finish(cfg, collected)
            return

        emit({
            "event": "done",
            "artifacts": [{"name": name, "format": fmt, "bytes": size}],
            # Поля, которых воркер не знает: §4.2 требует их ИГНОРИРОВАТЬ, а не
            # падать. Настоящий ACE-Step тоже присылает метаданные (seed, bpm).
            "meta": {"engine": "mock-ace-step", "seed": req.get("seed", 0),
                     "durationSec": req.get("durationSec", 0)},
            "jobId": job_id,
        })
        self._finish(cfg, collected)

    def _finish(self, cfg, collected):
        """Закрыть поток (NDJSON) или отдать единственный объект."""
        if cfg["stream"]:
            try:
                self.wfile.write(b"0\r\n\r\n")
                self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError):
                pass
            return
        if not collected:
            self._send_json(500, {"event": "error", "code": "engine_bug",
                                  "message": "нет ни одного события"})
            return
        self._send_json(200, collected[-1])


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, handler, state, token):
        ThreadingHTTPServer.__init__(self, addr, handler)
        self.state = state
        self.token = token


def main(argv=None):
    ap = argparse.ArgumentParser(description="ACE-Step-совместимый мок движка медиа")
    ap.add_argument("--host", default="127.0.0.1", help="адрес прослушивания")
    ap.add_argument("--port", type=int, default=18098, help="порт (по умолчанию 18098)")
    ap.add_argument("--token", default=os.environ.get("MOCK_ENGINE_TOKEN", ""),
                    help="X-API-Token (пусто — без авторизации)")
    ap.add_argument("--delay-ms", type=int, default=10, help="задержка шага, мс")
    ap.add_argument("--steps", type=int, default=3, help="шагов по умолчанию")
    ap.add_argument("--stream", action="store_true",
                    help="отвечать NDJSON-потоком (по умолчанию — один JSON-объект)")
    ap.add_argument("--single-object", action="store_true",
                    help="то же, что без --stream: один объект (оставлено для явности)")
    ap.add_argument("--no-lifecycle", action="store_true", help="501 на /load и /unload")
    ap.add_argument("--no-cancel", action="store_true", help="404 на /cancel")
    args = ap.parse_args(argv)

    stream = bool(args.stream) and not bool(args.single_object)
    state = EngineState(args.delay_ms, args.steps, stream,
                        args.no_lifecycle, args.no_cancel)
    srv = Server((args.host, args.port), Handler, state, args.token)
    sys.stderr.write(
        "mock-media-engine: http://%s:%d stream=%s lifecycle=%s cancel=%s\n"
        % (args.host, args.port, stream,
           "off" if args.no_lifecycle else "on",
           "off" if args.no_cancel else "on"))
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
