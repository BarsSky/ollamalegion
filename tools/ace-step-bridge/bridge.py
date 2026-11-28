#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""bridge.py — мост между протоколом медиа-воркера (http_json) и REST API ACE-Step 1.5.

ЗАЧЕМ МОСТ, А НЕ АДАПТЕР ВНУТРИ ДВИЖКА. ACE-Step 1.5 уже отдаёт свой HTTP-API
(`uv run acestep-api`, порт 8001: /release_task → /query_result → /v1/audio), но
контракт у него другой: асинхронные задачи с положительной нумерацией статусов,
ответ в конверте `{data, code, error}`, файл отдаётся ссылкой, а прогресса нет
вовсе. Воркеру нужен ровно один протокол (docs/features/media-engines.ru.md §4):
NDJSON-события progress/done/error, артефакт в `outputDir`, `cancelGenerating`.
Мост переводит одно в другое и остаётся маленьким: ни torch, ни весов, ни CUDA —
поэтому его образ собирается за секунды и проверяется без GPU.

ЧТО ПЕРЕВОДИТСЯ:

    наш http_json                      ACE-Step 1.5 REST
    GET  /health                  →    GET  /health
    POST /generate (NDJSON)       →    POST /release_task + POST /query_result (опрос)
    артефакт в outputDir          ←    GET  /v1/audio?path=...
    POST /load                    →    POST /v1/init
    POST /unload                  →    501 (у апстрима нет выгрузки модели)
    POST /cancel                  →    501: отмена В ПОЛЁТЕ невозможна
                                       (воркер объявляет cancelGenerating=false,
                                       отмена в очереди остаётся за воркером)

ПОЧЕМУ ПРОГРЕСС — ОЦЕНКА. У ACE-Step нет события прогресса: задача просто
становится status=1. Мост берёт `avg_job_seconds` из `/v1/stats` и показывает
`elapsed/avg` с потолком 90 %; 100 % приходит только с реальным done. Обещать
точность здесь нельзя, и врать «осталось 3 секунды» тоже.

ЗАПУСК:

    python tools/ace-step-bridge/bridge.py --port 18098 \\
        --upstream http://127.0.0.1:8001 --api-key "$ACESTEP_API_KEY" \\
        --token "$ACESTEP_BRIDGE_TOKEN"

ПЕРЕМЕННЫЕ ОКРУЖЕНИЯ (значения по умолчанию в скобках):

    ACESTEP_API_URL          апстрим (http://127.0.0.1:8001)
    ACESTEP_API_KEY          ключ апстрима → Authorization: Bearer
    ACESTEP_BRIDGE_TOKEN     наш X-API-Token на стороне воркера (пусто = без проверки)
    ACESTEP_BRIDGE_PORT      порт моста (18098)
    ACESTEP_POLL_SEC         период опроса задачи (1.0)
    ACESTEP_TIMEOUT_SEC      потолок прогона (900)
    ACESTEP_THINKING         просить у апстрима LM-планирование (true)
    ACESTEP_OUTPUT_ROOT      корень вывода НА СТОРОНЕ МОСТА (пусто = outputDir как есть)
"""

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

# Формат запроса → расширение файла. «audio» — алиас нашего протокола (§4.2).
FORMAT_EXT = {"wav": "wav", "audio": "wav", "flac": "flac", "mp3": "mp3"}

# Границы апстрима (docs/en/API.md §4.2): длительность 10-600 с, шаги 1-200.
MIN_DURATION_SEC = 10
MAX_DURATION_SEC = 600

# Коды ошибок апстрима, которые ПРИ ОПРОСЕ считаются транзиентными.
#
# ЗАЧЕМ. Пока апстрим считает клип, он занят: новое соединение для опроса может
# не приняться (очередь accept переполнена, IPv6-фолбэк после отказа IPv4).
# Живой случай (2026-11-28, стенд с настоящим ACE-Step): на 90-й секунде
# УСПЕШНОГО прогона мост получил «upstream_unreachable: Network is unreachable»
# и убил задачу, хотя WAV был готов через 20 с. Задача у апстрима при этом жива —
# значит ошибка связи при опросе НЕ повод её бросать. Постановка задачи
# (`release`) остаётся фатальной: не поставили — повторять нечего.
POLL_TRANSIENT_CODES = frozenset({
    "upstream_unreachable",
    "upstream_busy",
    "upstream_bad_json",
})


def is_transient_poll_error(code):
    """Транзиентная ли ошибка опроса (5xx и 429 — «сервер занят», задача жива)."""
    if code in POLL_TRANSIENT_CODES:
        return True
    return code.startswith("upstream_http_5") or code == "upstream_http_429"


class UpstreamError(Exception):
    """Ошибка обмена с ACE-Step: код для карточки задания + текст."""

    def __init__(self, code, message):
        Exception.__init__(self, message)
        self.code = code
        self.message = message


class Upstream(object):
    """Тонкий клиент ACE-Step REST API."""

    def __init__(self, base_url, api_key="", timeout=30.0):
        self.base = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout

    # --- низкий уровень ---------------------------------------------------
    def _request(self, method, path, payload=None, timeout=None):
        url = self.base + path
        data = None
        headers = {"Accept": "application/json"}
        if payload is not None:
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if self.api_key:
            headers["Authorization"] = "Bearer " + self.api_key
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=timeout or self.timeout) as resp:
                body = resp.read()
        except urllib.error.HTTPError as exc:
            # 429 — очередь апстрима полна; 401 — ключ; остальное — ошибка API.
            detail = ""
            try:
                detail = exc.read().decode("utf-8", "replace")[:400]
            except Exception:  # noqa: BLE001
                pass
            if exc.code == 429:
                raise UpstreamError("upstream_busy", "ACE-Step занят: очередь полна")
            raise UpstreamError("upstream_http_%d" % exc.code,
                                "ACE-Step ответил %d: %s" % (exc.code, detail))
        except (urllib.error.URLError, OSError) as exc:
            raise UpstreamError("upstream_unreachable",
                                "ACE-Step недоступен: %s" % exc)
        try:
            parsed = json.loads(body.decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            raise UpstreamError("upstream_bad_json", "некорректный JSON апстрима: %s" % exc)
        # Конверт {data,code,error}: code != 200 — ошибка даже при HTTP 200.
        if isinstance(parsed, dict) and parsed.get("code") not in (None, 200):
            raise UpstreamError("upstream_error",
                                str(parsed.get("error") or "код %s" % parsed.get("code")))
        return parsed.get("data") if isinstance(parsed, dict) else parsed

    def _download(self, path, timeout=None):
        url = self.base + path
        headers = {}
        if self.api_key:
            headers["Authorization"] = "Bearer " + self.api_key
        req = urllib.request.Request(url, headers=headers)
        try:
            with urllib.request.urlopen(req, timeout=timeout or self.timeout) as resp:
                return resp.read()
        except (urllib.error.HTTPError, urllib.error.URLError, OSError) as exc:
            raise UpstreamError("artifact_download", "не удалось скачать аудио: %s" % exc)

    # --- высокий уровень --------------------------------------------------
    def health(self):
        return self._request("GET", "/health", timeout=5)

    def llm_initialized(self):
        """Инициализирован ли у апстрима 5Hz LM.

        ЗАЧЕМ. `thinking=true` (LM-планирование) без загруженного LM — это НЕ
        мягкая деградация, а отказ задачи: ACE-Step возвращает status=2 с
        RuntimeError «LLM not initialized at startup». На 8 ГБ LM не влезает
        (DiT один занимает ~6 ГБ), поэтому оператор штатно держит
        ACESTEP_INIT_LLM=false — и мост обязан не просить то, чего нет.
        Возвращает None, если состояние узнать не удалось («не знаем» — не повод
        менять поведение, оставляем как настроено).
        """
        try:
            data = self.health()
        except UpstreamError:
            return None
        if not isinstance(data, dict):
            return None
        value = data.get("llm_initialized")
        return value if isinstance(value, bool) else None

    def models(self):
        data = self._request("GET", "/v1/models", timeout=10)
        return data if isinstance(data, dict) else {}

    def stats(self):
        try:
            data = self._request("GET", "/v1/stats", timeout=5)
        except UpstreamError:
            return {}
        return data if isinstance(data, dict) else {}

    def release(self, payload):
        data = self._request("POST", "/release_task", payload)
        if not isinstance(data, dict) or not data.get("task_id"):
            raise UpstreamError("upstream_bad_task",
                                "ACE-Step не вернул task_id: %r" % (data,))
        return data

    def query(self, task_id):
        data = self._request("POST", "/query_result", {"task_id_list": [task_id]})
        items = data if isinstance(data, list) else (data or {}).get("results") or []
        for item in items:
            if str(item.get("task_id")) == str(task_id):
                return item
        return {}

    def download_audio(self, file_url):
        return self._download(file_url)

    def init_model(self, model):
        return self._request("POST", "/v1/init", {"model": model}, timeout=120)


def parse_task_result(item):
    """`result` апстрима — JSON-СТРОКА со списком файлов (docs §5.3), не объект.

    Отсюда терпимость: строка, список, объект — всё приводим к списку записей.
    Иначе успешная задача выглядела бы как «нет результата».
    """
    raw = item.get("result")
    if raw is None:
        return []
    if isinstance(raw, str):
        try:
            raw = json.loads(raw)
        except ValueError:
            return []
    if isinstance(raw, dict):
        # Иногда вместо списка приходит одна запись.
        return [raw]
    return raw if isinstance(raw, list) else []


def pick_file(entries):
    """Первая запись со статусом 1 (успех) и непустым `file`."""
    for entry in entries:
        if not isinstance(entry, dict):
            continue
        status = entry.get("status")
        if status in (None, 1) and entry.get("file"):
            return entry
    return None


class JobAborted(Exception):
    """Клиент ушёл: писать события больше некуда."""


class BridgeHandler(BaseHTTPRequestHandler):
    server_version = "ace-step-bridge/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        sys.stderr.write("ace-step-bridge: " + (fmt % args) + "\n")

    # --- служебное -------------------------------------------------------
    def _auth_ok(self):
        if not self.server.token:
            return True
        got = self.headers.get("X-API-Token") or ""
        if not got:
            auth = self.headers.get("Authorization") or ""
            if auth.lower().startswith("bearer "):
                got = auth[7:]
        return got == self.server.token

    def _read_json(self, limit=1 << 20):
        try:
            length = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            length = 0
        if length <= 0:
            return {}
        return json.loads(self.rfile.read(min(length, limit)).decode("utf-8"))

    def _send_json(self, status, payload):
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _unauthorized(self):
        self._send_json(401, {"error": "unauthorized"})

    # --- GET -------------------------------------------------------------
    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/health":
            # /health без нашего токена: healthcheck не должен зависеть от
            # секрета. Но он ЧЕСТНО проверяет апстрим: «мост жив, движка нет» —
            # это состояние, которое оператор обязан видеть как unreachable.
            try:
                self.server.upstream.health()
            except UpstreamError as exc:
                self._send_json(503, {"status": "degraded", "error": exc.message,
                                      "code": exc.code, "upstream": self.server.upstream.base})
                return
            self._send_json(200, {"status": "ok", "service": "ace-step-bridge",
                                  "upstream": self.server.upstream.base})
            return
        if not self._auth_ok():
            self._unauthorized()
            return
        if path == "/capabilities":
            formats = ["wav", "flac", "mp3"]
            models = []
            try:
                info = self.server.upstream.models()
                for m in info.get("models") or []:
                    name = m.get("name") if isinstance(m, dict) else str(m)
                    if name:
                        models.append({"name": name, "default": bool(m.get("is_default"))})
            except UpstreamError as exc:
                self._send_json(503, {"error": exc.message, "code": exc.code})
                return
            self._send_json(200, {
                "engines": [{"name": "ace-step-1.5", "status": "ready",
                             "models": models, "formats": formats}],
                "formats": {"audio": formats},
                "cancelGenerating": False,
                "thinking": bool(self.server.thinking),
                "upstream": self.server.upstream.base,
                "note": "мост: наш http_json → ACE-Step REST; отмена в полёте недоступна",
            })
            return
        self._send_json(404, {"error": "unknown path", "path": path})

    # --- POST ------------------------------------------------------------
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
            # §4.3: настоящая отмена — закрытое соединение. У ACE-Step нет
            # отмены задачи, поэтому честно 501, а не «ok» (иначе клиент ждёт
            # остановки, которой не будет).
            self._send_json(501, {"error": "cancel unsupported by ACE-Step API",
                                  "hint": "отмена в очереди работает на воркере; "
                                          "запущенная задача довершится на движке"})
        elif path == "/load":
            model = str(body.get("model") or "")
            try:
                data = self.server.upstream.init_model(model) if model else {}
            except UpstreamError as exc:
                self._send_json(502, {"error": exc.message, "code": exc.code})
                return
            self._send_json(200, {"status": "ok", "model": model, "upstream": data})
        elif path == "/unload":
            # §4.4: 501 = «движок не управляет жизненным циклом». У ACE-Step
            # модель снимается только рестартом сервиса.
            self._send_json(501, {"error": "unload unsupported by ACE-Step API"})
        else:
            self._send_json(404, {"error": "unknown path", "path": path})

    # --- генерация -------------------------------------------------------
    def _emit_factory(self):
        """Поток NDJSON: каждое событие отдельным чанком (Transfer-Encoding)."""
        # Соединение одноразовое: воркер читает поток до `done` и закрывает
        # соединение. Без этого флага сервер попытается прочитать СЛЕДУЮЩИЙ
        # запрос из уже сброшенного сокета и напечатает traceback
        # ConnectionResetError на каждый успешный прогон (шум в журнале).
        self.close_connection = True
        self.send_response(200)
        self.send_header("Content-Type", "application/x-ndjson")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()

        def emit(obj):
            line = json.dumps(obj, ensure_ascii=False).encode("utf-8")
            try:
                self.wfile.write(("%x\r\n" % (len(line) + 1)).encode("ascii"))
                self.wfile.write(line + b"\n")
                self.wfile.write(b"\r\n")
                self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError):
                raise JobAborted()
        return emit

    def _finish_stream(self, emit, obj):
        try:
            emit(obj)
        except JobAborted:
            return
        try:
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()
        except (BrokenPipeError, ConnectionResetError):
            pass

    def _generate(self, req):
        output_dir = str(req.get("outputDir") or "")
        fmt = str(req.get("format") or "wav").lower()
        if not output_dir:
            self._send_json(400, {"error": "outputDir обязателен"})
            return
        ext = FORMAT_EXT.get(fmt)
        if not ext:
            self._send_json(400, {"error": "мост отдаёт wav|flac|mp3, запрошен %s" % fmt})
            return

        payload = self._release_payload(req, ext)
        emit = self._emit_factory()
        try:
            # 1. Поставить задачу у апстрима.
            try:
                task = self.server.upstream.release(payload)
            except UpstreamError as exc:
                self._finish_stream(emit, {"event": "error", "code": exc.code,
                                           "message": exc.message})
                return
            task_id = str(task.get("task_id"))

            # 2. Опрос. Прогресс — ОЦЕНКА по avg_job_seconds (см. докстринг).
            avg = 0.0
            try:
                stats = self.server.upstream.stats()
                avg = float((stats.get("avg_job_seconds") or 0) or 0)
            except (TypeError, ValueError):
                avg = 0.0
            started = time.time()
            deadline = started + self.server.timeout_sec
            last_percent = -1
            item = {}
            consecutive_poll_errors = 0
            while True:
                if time.time() > deadline:
                    self._finish_stream(emit, {
                        "event": "error", "code": "timeout",
                        "message": "ACE-Step не закончил за %d с" % self.server.timeout_sec})
                    return
                try:
                    item = self.server.upstream.query(task_id)
                    consecutive_poll_errors = 0
                except UpstreamError as exc:
                    # Ошибка СВЯЗИ при опросе ≠ задача умерла (см. POLL_TRANSIENT_CODES).
                    if not is_transient_poll_error(exc.code):
                        self._finish_stream(emit, {"event": "error", "code": exc.code,
                                                   "message": exc.message})
                        return
                    consecutive_poll_errors += 1
                    limit = max(3, int(30.0 / max(self.server.poll_sec, 0.1)))
                    if consecutive_poll_errors > limit:
                        self._finish_stream(emit, {
                            "event": "error", "code": "upstream_unavailable",
                            "message": "ACE-Step недоступен %d опросов подряд: %s"
                                       % (consecutive_poll_errors, exc.message)})
                        return
                    print("ace-step-bridge: опрос не удался (%s), повтор %d/%d"
                          % (exc.code, consecutive_poll_errors, limit), flush=True)
                    time.sleep(self.server.poll_sec)
                    continue
                status = item.get("status")
                if status == 1:
                    break
                if status == 2:
                    message = ""
                    entries = parse_task_result(item)
                    for entry in entries:
                        if isinstance(entry, dict) and entry.get("error"):
                            message = str(entry.get("error"))
                            break
                    self._finish_stream(emit, {
                        "event": "error", "code": "acestep_failed",
                        "message": message or "ACE-Step вернул status=2 без описания"})
                    return
                elapsed = time.time() - started
                if avg > 0:
                    percent = min(90, int(100 * elapsed / avg))
                else:
                    percent = 0
                if percent != last_percent:
                    last_percent = percent
                    try:
                        emit({"event": "progress", "percent": percent,
                              "stage": "queued" if elapsed < 1.0 else "generating"})
                    except JobAborted:
                        # Клиент ушёл (отмена). Задача у апстрима продолжит
                        # считаться — это записано в каталоге (cancelGenerating
                        # = false) и в §4.3 документации.
                        return
                time.sleep(self.server.poll_sec)

            # 3. Скачать аудио и положить в каталог задания.
            entry = pick_file(parse_task_result(item))
            if entry is None:
                self._finish_stream(emit, {
                    "event": "error", "code": "no_artifact",
                    "message": "ACE-Step отдал status=1 без файла"})
                return
            try:
                blob = self.server.upstream.download_audio(str(entry["file"]))
            except UpstreamError as exc:
                self._finish_stream(emit, {"event": "error", "code": exc.code,
                                           "message": exc.message})
                return
            name = "output." + ext
            try:
                os.makedirs(output_dir, exist_ok=True)
                with open(os.path.join(output_dir, name), "wb") as fh:
                    fh.write(blob)
            except OSError as exc:
                self._finish_stream(emit, {"event": "error", "code": "artifact_write",
                                           "message": str(exc)})
                return
            metas = entry.get("metas") if isinstance(entry.get("metas"), dict) else {}
            self._finish_stream(emit, {
                "event": "done",
                "artifacts": [{"name": name, "format": ext, "bytes": len(blob)}],
                # Поля, которых воркер не знает, он обязан игнорировать (§4.2).
                "meta": {"engine": "ace-step-1.5", "upstream_task": task_id,
                         "dit_model": entry.get("dit_model"),
                         "seed": entry.get("seed_value"),
                         "bpm": metas.get("bpm"), "durationSec": metas.get("duration")},
            })
        except JobAborted:
            return

    def _release_payload(self, req, ext):
        """Перевод нашего тела в тело /release_task (docs/en/API.md §4.2)."""
        payload = {"audio_format": ext}
        prompt = str(req.get("prompt") or "")
        lyrics = str(req.get("lyrics") or "")
        if prompt:
            payload["prompt"] = prompt
        if lyrics:
            payload["lyrics"] = lyrics
        model = str(req.get("model") or "")
        if model:
            payload["model"] = model
        steps = int(req.get("steps") or 0)
        if steps > 0:
            payload["inference_steps"] = min(steps, 200)
        duration = float(req.get("durationSec") or 0)
        if duration > 0:
            payload["audio_duration"] = max(MIN_DURATION_SEC,
                                            min(duration, MAX_DURATION_SEC))
        seed = int(req.get("seed") or 0)
        if seed > 0:
            payload["use_random_seed"] = False
            payload["seed"] = seed
        # thinking — только если у апстрима реально есть LM: иначе задача падает
        # (status=2 «LLM not initialized»), и клиент видит отказ движка вместо
        # музыки. Состояние узнаём у апстрима, а не угадываем.
        thinking = bool(self.server.thinking)
        if thinking:
            llm = self.server.upstream.llm_initialized()
            if llm is False:
                self.server.note_llm_off()
                thinking = False
        payload["thinking"] = thinking

        # params — исходное тело запроса: движок вправе понять свои поля, которых
        # воркер не знает (турбо/bpm/key_scale/…). Передаём «как есть», не
        # изобретая значений: чужой ключ апстрим просто проигнорирует.
        extra = req.get("params")
        if isinstance(extra, dict):
            for key in ("bpm", "key_scale", "keyscale", "time_signature",
                        "timesignature", "task_type", "use_format", "sample_query",
                        "thinking", "lm_model_path", "lm_backend", "infer_method",
                        "shift", "guidance_scale", "batch_size"):
                if key in extra and key not in payload:
                    payload[key] = extra[key]
        return payload


class BridgeServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, handler, upstream, token, poll_sec, timeout_sec, thinking):
        ThreadingHTTPServer.__init__(self, addr, handler)
        self.upstream = upstream
        self.token = token
        self.poll_sec = poll_sec
        self.timeout_sec = timeout_sec
        self.thinking = thinking
        self._llm_note = False

    def note_llm_off(self):
        """Однократная запись в журнал: LM у апстрима выключен, thinking снят."""
        if self._llm_note:
            return
        self._llm_note = True
        sys.stderr.write("ace-step-bridge: upstream has no 5Hz LM initialized — "
                         "thinking disabled for this run (ACESTEP_INIT_LLM=false?)\n")


def env_bool(name, default):
    raw = (os.environ.get(name) or "").strip().lower()
    if raw == "":
        return default
    return raw not in ("0", "false", "off", "no")


def main(argv=None):
    ap = argparse.ArgumentParser(description="мост http_json ↔ ACE-Step 1.5 REST API")
    ap.add_argument("--host", default="0.0.0.0")
    ap.add_argument("--port", type=int,
                    default=int(os.environ.get("ACESTEP_BRIDGE_PORT") or 18098))
    ap.add_argument("--upstream", default=os.environ.get("ACESTEP_API_URL")
                    or "http://127.0.0.1:8001")
    ap.add_argument("--api-key", default=os.environ.get("ACESTEP_API_KEY") or "")
    ap.add_argument("--token", default=os.environ.get("ACESTEP_BRIDGE_TOKEN") or "")
    ap.add_argument("--poll-sec", type=float,
                    default=float(os.environ.get("ACESTEP_POLL_SEC") or 1.0))
    ap.add_argument("--timeout-sec", type=int,
                    default=int(os.environ.get("ACESTEP_TIMEOUT_SEC") or 900))
    ap.add_argument("--thinking", dest="thinking", action="store_true", default=None)
    ap.add_argument("--no-thinking", dest="thinking", action="store_false")
    args = ap.parse_args(argv)
    thinking = env_bool("ACESTEP_THINKING", True) if args.thinking is None else args.thinking

    upstream = Upstream(args.upstream, args.api_key)
    srv = BridgeServer((args.host, args.port), BridgeHandler, upstream,
                       args.token, args.poll_sec, args.timeout_sec, thinking)
    sys.stderr.write("ace-step-bridge: http://%s:%d → %s (thinking=%s, poll=%.1fs)\n"
                     % (args.host, args.port, upstream.base, thinking, args.poll_sec))
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
