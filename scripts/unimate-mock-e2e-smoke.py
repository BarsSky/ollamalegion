#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""unimate-mock-e2e-smoke.py - сквозная проверка UniMate без GPU.

ЧТО ПОДНИМАЕТСЯ (без Docker, без GPU, без весов):
  balancer (stub) -> unimateworker -> tools/mock-unimate-engine (Python, http_json)

ЧТО ПРОВЕРЯЕТСЯ:
  * саморегистрация unimateworker (backendType=unimate, unimatePort);
  * /api/v1/unimate/* (админ-поверхность WebUI) и /v1/unimate/* (клиент);
  * загрузка humanoid.glb (20 костей), разметка, facePair, cond/summary/preview;
  * задание glb+fbx × 2 репликации: 6 артефактов, статус done, Range 206;
  * ошибки 400 prompt_required / asset_not_found, 409 asset_not_preprocessed;
  * autoPreprocess:true для загруженного, но не размеченного рига;
  * отмена running-задания (закрытие соединения + POST /cancel);
  * 401 без токена на /v1/unimate/*.

ЗАПУСК:
  python scripts/unimate-mock-e2e-smoke.py
  python scripts/unimate-mock-e2e-smoke.py --skip-build
"""
import argparse
import json
import os
import pathlib
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

ROOT = pathlib.Path(__file__).resolve().parent.parent
PASS = 0
FAIL = 0


def check(name, ok, detail=""):
    global PASS, FAIL
    if ok:
        PASS += 1
        print("  PASS  %s %s" % (name, detail))
    else:
        FAIL += 1
        print("  FAIL  %s %s" % (name, detail))


def free_port(start):
    for port in range(start, start + 200):
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            try:
                s.bind(("127.0.0.1", port))
                return port
            except OSError:
                continue
    raise RuntimeError("нет свободного порта начиная с %d" % start)


def http(method, url, body=None, headers=None, timeout=20):
    h = dict(headers or {})
    data = body
    if isinstance(body, (dict, list)):
        data = json.dumps(body, ensure_ascii=False).encode("utf-8")
        h.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, headers=h, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read(), dict(resp.headers)
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read(), dict(exc.headers)
    except Exception as exc:  # noqa: BLE001
        return -1, ("error: %s" % exc).encode(), {}


def jbody(raw):
    try:
        return json.loads(raw.decode("utf-8"))
    except Exception:  # noqa: BLE001
        return None


def wait_health(url, timeout=20):
    end = time.time() + timeout
    while time.time() < end:
        status, _, _ = http("GET", url, timeout=2)
        if status == 200:
            return True
        time.sleep(0.2)
    return False


def wait_job(base, job_id, headers, want=("done", "failed", "cancelled"), timeout=25, query=""):
    end = time.time() + timeout
    last = None
    while time.time() < end:
        status, raw, _ = http("GET", "%s/%s%s" % (base, job_id, query), headers=headers, timeout=5)
        last = jbody(raw) or {}
        if last.get("status") in want:
            return last
        time.sleep(0.15)
    return last or {}


def multipart(filename, data):
    boundary = "----unimate" + uuid.uuid4().hex
    body = (("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
             "Content-Type: model/gltf-binary\r\n\r\n") % (boundary, filename)).encode("utf-8")
    body += data + ("\r\n--%s--\r\n" % boundary).encode("utf-8")
    return body, "multipart/form-data; boundary=%s" % boundary


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--skip-build", action="store_true")
    ap.add_argument("--python", default=sys.executable)
    args = ap.parse_args()

    work = pathlib.Path(tempfile.mkdtemp(prefix="unimate-e2e-"))
    print("work dir:", work)
    token = "unimate-e2e-token"
    engine_token = "unimate-engine-e2e-token"
    lb_proxy = free_port(18220)
    lb_api = free_port(lb_proxy + 1)
    lb_openai = free_port(lb_api + 1)
    worker_port = free_port(lb_openai + 1)
    engine_port = free_port(worker_port + 1)
    api = "http://127.0.0.1:%d" % lb_api
    proxy = "http://127.0.0.1:%d" % lb_proxy
    worker = "http://127.0.0.1:%d" % worker_port
    engine = "http://127.0.0.1:%d" % engine_port

    balancer_exe = work / ("balancer.exe" if os.name == "nt" else "balancer")
    worker_exe = work / ("unimateworker.exe" if os.name == "nt" else "unimateworker")
    catalog = work / "unimate-catalog.json"
    state = work / "state.json"
    artifacts = work / "artifacts"
    assets = work / "assets"
    data_dir = work / "data"
    logs = []

    catalog.write_text(json.dumps({
        "version": 1,
        "engines": [{
            "id": "mock-engine", "kind": "motion", "protocol": "http_json",
            "endpoint": engine, "tokenEnv": "UNIMATE_TEST_ENGINE_TOKEN",
            "enabled": True, "cancelGenerating": True, "timeoutSec": 60,
            "models": [{
                "id": "mock-walk", "vramMb": 256, "formats": ["glb", "fbx", "png"],
                "default": True, "maxFrames": 60, "fps": 30, "license": "MIT (mock)",
            }],
        }],
    }), encoding="utf-8")

    procs = []

    def start(exe, argv, env=None, name=None):
        out = open(work / ((name or "proc") + ".log"), "wb")
        logs.append(out)
        e = os.environ.copy()
        if env:
            e.update(env)
        p = subprocess.Popen([str(exe)] + [str(x) for x in argv], cwd=str(ROOT),
                             env=e, stdout=out, stderr=subprocess.STDOUT)
        procs.append((name or str(exe), p))
        return p

    try:
        if not args.skip_build:
            print("building balancer + unimateworker ...")
            subprocess.run(["go", "build", "-tags", "llama_stub", "-o", str(balancer_exe), "./cmd/balancer"],
                           cwd=str(ROOT), check=True)
            subprocess.run(["go", "build", "-tags", "llama_stub", "-o", str(worker_exe), "./cmd/unimateworker"],
                           cwd=str(ROOT), check=True)
        else:
            # --skip-build: взять готовые бинарники из artifacts/ (как делает локальная разработка)
            src_bal = ROOT / "artifacts" / ("balancer.exe" if os.name == "nt" else "balancer")
            src_wrk = ROOT / "artifacts" / ("unimateworker.exe" if os.name == "nt" else "unimateworker")
            if not src_bal.exists() or not src_wrk.exists():
                raise RuntimeError("--skip-build: нет artifacts/balancer или artifacts/unimateworker")
            shutil.copyfile(src_bal, balancer_exe)
            shutil.copyfile(src_wrk, worker_exe)

        engine_env = os.environ.copy()
        start(args.python, [ROOT / "tools/mock-unimate-engine/server.py",
                            "--port", engine_port, "--host", "127.0.0.1",
                            "--token", engine_token, "--delay-ms", "20", "--steps", "3"],
              env=engine_env, name="engine")
        check("E1 mock engine /health", wait_health(engine + "/health"), engine)

        bal_env = {
            "LB_HOST": "127.0.0.1", "LB_PORT": str(lb_proxy), "LB_API_PORT": str(lb_api),
            "LB_OPENAI_PORT": str(lb_openai), "LB_STATE_PATH": str(state),
            "LB_DATA_DIR": str(data_dir), "AUTH_ENABLED": "false",
            "LB_ALLOW_ENV_FALLBACK": "true", "UNIMATE_API_TOKEN": token,
        }
        start(balancer_exe, ["-config", work / "no-config.json"], env=bal_env, name="balancer")
        up = False
        for _ in range(60):
            time.sleep(0.25)
            if http("GET", api + "/api/v1/ping", timeout=2)[0] > 0:
                up = True
                break
        check("E2 balancer API up", up, "api=%s" % api)
        if not up:
            raise RuntimeError("балансер не поднялся")

        worker_env = {
            "UNIMATE_TEST_ENGINE_TOKEN": engine_token,
            "UNIMATE_API_TOKEN": token,
            "UNIMATE_BALANCER_URL": api,
            "UNIMATE_BALANCER_TOKEN": token,
            "UNIMATE_BACKEND_ID": "unimate-e2e",
            "UNIMATE_ADVERTISE_HOST": "127.0.0.1",
        }
        start(worker_exe, ["--port", worker_port, "--catalog", catalog,
                           "--artifacts-dir", artifacts, "--assets-dir", assets,
                           "--max-active", "4"], env=worker_env, name="worker")
        check("E3 unimateworker /health", wait_health(worker + "/health"), worker)

        # self-registration
        backend = None
        end = time.time() + 30
        while time.time() < end:
            st, raw, _ = http("GET", api + "/api/v1/backends?includeUnhealthy=true")
            j = jbody(raw) or {}
            for b in j.get("backends", []):
                if b.get("id") == "unimate-e2e":
                    backend = b
                    break
            if backend and backend.get("status") == "healthy":
                break
            time.sleep(0.3)
        check("E4 self-registration type=unimate", bool(backend) and backend.get("type") == "unimate",
              str(backend and backend.get("type")))
        check("E5 backend healthy + unimatePort",
              bool(backend) and backend.get("status") == "healthy" and backend.get("unimatePort") == worker_port,
              "status=%s port=%s" % (backend and backend.get("status"), backend and backend.get("unimatePort")))

        admin_h = {}
        # admin backends/capabilities/engines/models
        st, raw, _ = http("GET", api + "/api/v1/unimate/backends")
        j = jbody(raw) or {}
        check("E6 GET /api/v1/unimate/backends", st == 200 and any(b.get("id") == "unimate-e2e" for b in j.get("backends", [])),
              "http=%s" % st)
        st, raw, _ = http("GET", api + "/api/v1/unimate/capabilities?backend=unimate-e2e")
        caps = jbody(raw) or {}
        check("E7 capabilities via admin proxy", st == 200 and caps.get("surface") == "/api/unimate"
              and (caps.get("limits") or {}).get("vramEstimateMb") == 256, "http=%s" % st)
        st, raw, _ = http("GET", api + "/api/v1/unimate/engines?backend=unimate-e2e")
        engs = jbody(raw) or {}
        first = (engs.get("engines") or [{}])[0]
        check("E8 live engine probe ready", st == 200 and first.get("status") == "ready",
              "http=%s status=%s" % (st, first.get("status")))
        st, raw, _ = http("GET", api + "/api/v1/unimate/models?backend=unimate-e2e")
        models = jbody(raw) or {}
        check("E9 models endpoint has mock-walk", st == 200 and any(m.get("id") == "mock-walk" for m in models.get("models", [])),
              "http=%s" % st)

        # external-agent contract (stage 1): live document from the balancer
        st, raw, _ = http("GET", api + "/api/v1/unimate/contract")
        contract = jbody(raw) or {}
        surfaces = contract.get("surfaces") or {}
        tools = {t.get("name"): t for t in (contract.get("tools") or [])}
        check("E9b GET /api/v1/unimate/contract -> 200 with surfaces/tools",
              st == 200 and contract.get("version") == "1.0"
              and surfaces.get("client", {}).get("path") == "/v1/unimate"
              and surfaces.get("admin", {}).get("path") == "/api/v1/unimate"
              and set(tools) == {"list_animation_rigs", "generate_animation", "get_animation_job"},
              "http=%s tools=%s" % (st, sorted(tools)))
        gen_schema = (tools.get("generate_animation") or {}).get("inputSchema") or {}
        job_schema = (tools.get("get_animation_job") or {}).get("inputSchema") or {}
        check("E9c contract tool schemas match the published API",
              gen_schema.get("required") == ["assetId", "prompt"]
              and (gen_schema.get("properties") or {}).get("prompt", {}).get("maxLength") == 300
              and (gen_schema.get("properties") or {}).get("format", {}).get("enum") == ["glb", "glb+fbx"]
              and job_schema.get("required") == ["jobId"]
              and (contract.get("limits") or {}).get("maxRepetitions") == 4,
              "generate=%s" % (gen_schema.get("required"),))

        # upload + preprocess
        rig = (ROOT / "tools/unimate-fixtures/humanoid.glb").read_bytes()
        body, ctype = multipart("humanoid.glb", rig)
        st, raw, _ = http("POST", api + "/api/v1/unimate/assets?backend=unimate-e2e", body=body,
                          headers={"Content-Type": ctype})
        card = jbody(raw) or {}
        check("E10 upload rig 201 uploaded", st == 201 and card.get("status") == "uploaded",
              "http=%s id=%s" % (st, card.get("id")))
        asset_id = card.get("id")
        st, raw, _ = http("POST", api + "/api/v1/unimate/assets/%s/preprocess?backend=unimate-e2e" % asset_id,
                          body=b"{}", headers={"Content-Type": "application/json"})
        pre = jbody(raw) or {}
        check("E11 preprocess -> preprocessed, joints=20, facePair",
              st == 200 and pre.get("status") == "preprocessed" and pre.get("joints") == 20
              and pre.get("facePair") == "Left/Right Thigh",
              "http=%s status=%s joints=%s facePair=%s" % (st, pre.get("status"), pre.get("joints"), pre.get("facePair")))
        check("E11b preview/summary files listed", set((pre.get("files") or {}).keys()) == {"preview", "summary"},
              str(pre.get("files")))

        # admin job glb+fbx x2
        job_body = {"assetId": asset_id, "prompt": "An object walks forward.",
                    "model": "mock-engine/mock-walk", "format": "glb+fbx",
                    "numRepetitions": 2, "seed": 42, "cfgScale": 3.0}
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e", body=job_body)
        job = jbody(raw) or {}
        check("E12 admin POST job 202 queued", st == 202 and job.get("status") == "queued"
              and job.get("engine") == "mock-engine", "http=%s id=%s" % (st, job.get("id")))
        job_id = job.get("id")
        final = wait_job(api + "/api/v1/unimate/jobs", job_id, admin_h, query="?backend=unimate-e2e")
        arts = final.get("artifacts") or []
        fmts = {}
        for a in arts:
            fmts[a.get("format")] = fmts.get(a.get("format"), 0) + 1
        check("E13 job done with 6 artifacts", final.get("status") == "done" and len(arts) == 6
              and fmts == {"glb": 2, "fbx": 2, "png": 2},
              "status=%s n=%s fmt=%s" % (final.get("status"), len(arts), fmts))
        check("E13b card fields/prompt/params", final.get("prompt") == "An object walks forward."
              and final.get("assetName") == "humanoid" and final.get("model") == "mock-walk"
              and (final.get("params") or {}).get("numRepetitions") == 2,
              "prompt=%r" % final.get("prompt"))

        # artifact via admin with Range
        glb = next((a for a in arts if a.get("format") == "glb"), {})
        st, raw, headers = http("GET", api + "/api/v1/unimate/artifacts/%s/%s?backend=unimate-e2e" %
                                (job_id, glb.get("name")), headers={"Range": "bytes=0-3"})
        check("E14 artifact Range 206 glTF", st == 206 and raw[:4] == b"glTF",
              "http=%s bytes=%r cr=%s" % (st, raw[:4], headers.get("Content-Range")))
        # download PNG and FBX through admin
        png = next((a for a in arts if a.get("format") == "png"), {})
        fbx = next((a for a in arts if a.get("format") == "fbx"), {})
        st1, raw1, _ = http("GET", api + "/api/v1/unimate/artifacts/%s/%s?backend=unimate-e2e" % (job_id, png.get("name")))
        st2, raw2, _ = http("GET", api + "/api/v1/unimate/artifacts/%s/%s?backend=unimate-e2e" % (job_id, fbx.get("name")))
        check("E15 PNG magic + FBX header", st1 == 200 and raw1[:8] == b"\x89PNG\r\n\x1a\n"
              and st2 == 200 and raw2[:4] == b"; FB", "png=%s fbx=%s" % (st1, st2))

        # status filter
        st, raw, _ = http("GET", api + "/api/v1/unimate/jobs?status=done&backend=unimate-e2e")
        jl = jbody(raw) or {}
        check("E16 ?status=done filter", st == 200 and (jl.get("count") or 0) >= 1, "count=%s" % jl.get("count"))

        # public surface through proxy port: needs worker token
        st, raw, _ = http("GET", proxy + "/v1/unimate/capabilities", headers={"X-API-Token": token})
        check("E17 public /v1/unimate/capabilities", st == 200 and (jbody(raw) or {}).get("surface") == "/api/unimate",
              "http=%s" % st)
        st, raw, _ = http("POST", proxy + "/v1/unimate/jobs",
                          body={"assetId": asset_id, "prompt": "An object runs forward.", "format": "glb"},
                          headers={"X-API-Token": token})
        pjob = jbody(raw) or {}
        check("E18 public POST /v1/unimate/jobs 202", st == 202 and pjob.get("id"), "http=%s" % st)
        pfinal = wait_job(proxy + "/v1/unimate/jobs", pjob.get("id"), {"X-API-Token": token})
        check("E19 public job done", pfinal.get("status") == "done" and len(pfinal.get("artifacts") or []) == 2,
              "status=%s arts=%s" % (pfinal.get("status"), len(pfinal.get("artifacts") or [])))
        st, raw, _ = http("POST", proxy + "/v1/unimate/jobs", body={"assetId": asset_id, "prompt": "x"})
        check("E20 public without token 401", st == 401, "http=%s" % st)

        # validation errors via admin
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e", body={"assetId": asset_id})
        err = (jbody(raw) or {}).get("error") or {}
        check("E21 prompt_required 400", st == 400 and err.get("code") == "prompt_required", "http=%s code=%s" % (st, err.get("code")))
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e",
                          body={"assetId": "nope-0000", "prompt": "An object walks."})
        err = (jbody(raw) or {}).get("error") or {}
        check("E22 asset_not_found 400 + available", st == 400 and err.get("code") == "asset_not_found"
              and isinstance(err.get("available"), list), "http=%s code=%s" % (st, err.get("code")))

        # second asset uploaded but NOT preprocessed -> 409; autoPreprocess true -> done
        body, ctype = multipart("humanoid2.glb", rig)
        st, raw, _ = http("POST", api + "/api/v1/unimate/assets?backend=unimate-e2e", body=body,
                          headers={"Content-Type": ctype})
        card2 = jbody(raw) or {}
        aid2 = card2.get("id")
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e",
                          body={"assetId": aid2, "prompt": "An object walks."})
        err = (jbody(raw) or {}).get("error") or {}
        check("E23 unprocessed asset 409", st == 409 and err.get("code") == "asset_not_preprocessed",
              "http=%s code=%s" % (st, err.get("code")))
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e",
                          body={"assetId": aid2, "prompt": "An object waves.", "autoPreprocess": True, "format": "glb"})
        aauto = jbody(raw) or {}
        afinal = wait_job(api + "/api/v1/unimate/jobs", aauto.get("id"), admin_h, query="?backend=unimate-e2e", timeout=30)
        check("E24 autoPreprocess true -> done", st == 202 and afinal.get("status") == "done",
              "http=%s status=%s" % (st, afinal.get("status")))
        st, raw, _ = http("GET", api + "/api/v1/unimate/assets/%s?backend=unimate-e2e" % aid2)
        check("E24b asset now preprocessed", st == 200 and (jbody(raw) or {}).get("status") == "preprocessed",
              "http=%s" % st)

        # cancel running job: inject a slow mock run
        st, raw, _ = http("POST", engine + "/mode", body={"delayMs": 300, "steps": 8},
                          headers={"X-API-Token": engine_token})
        check("E25 engine /mode delay injected", st == 200, "http=%s" % st)
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e",
                          body={"assetId": asset_id, "prompt": "An object stands still, shifting weight."})
        cjob = jbody(raw) or {}
        time.sleep(0.35)
        st_del, raw_del, _ = http("DELETE", api + "/api/v1/unimate/jobs/%s?backend=unimate-e2e" % cjob.get("id"))
        cfinal = wait_job(api + "/api/v1/unimate/jobs", cjob.get("id"), admin_h, query="?backend=unimate-e2e", timeout=15)
        check("E26 cancel job -> cancelled", st_del in (200, 202) and cfinal.get("status") == "cancelled",
              "delete=%s final=%s" % (st_del, cfinal.get("status")))
        http("POST", engine + "/mode", body={"delayMs": 20, "steps": 3}, headers={"X-API-Token": engine_token})

        # delete asset after jobs (second one)
        st, raw, _ = http("DELETE", api + "/api/v1/unimate/assets/%s?backend=unimate-e2e" % aid2)
        check("E27 delete asset", st == 200, "http=%s" % st)

        # failed job carries machine code (engine error event -> genjob ErrorCode)
        st, raw, _ = http("POST", engine + "/mode",
                          body={"failNext": True, "failCode": "cuda_oom",
                                "failMessage": "CUDA out of memory", "delayMs": 20, "steps": 3},
                          headers={"X-API-Token": engine_token})
        st, raw, _ = http("POST", api + "/api/v1/unimate/jobs?backend=unimate-e2e",
                          body={"assetId": asset_id, "prompt": "An object kicks with the right leg."})
        fjob = wait_job(api + "/api/v1/unimate/jobs", (jbody(raw) or {}).get("id"), admin_h,
                        query="?backend=unimate-e2e", timeout=15)
        check("E28 failed job error.code=cuda_oom",
              fjob.get("status") == "failed" and (fjob.get("error") or {}).get("code") == "cuda_oom",
              "status=%s error=%s" % (fjob.get("status"), fjob.get("error")))

    finally:
        for name, proc in reversed(procs):
            try:
                proc.terminate()
            except Exception:  # noqa: BLE001
                pass
        deadline = time.time() + 5
        for name, proc in procs:
            while proc.poll() is None and time.time() < deadline:
                time.sleep(0.1)
            if proc.poll() is None:
                try:
                    proc.kill()
                except Exception:  # noqa: BLE001
                    pass
        for f in logs:
            try:
                f.close()
            except Exception:  # noqa: BLE001
                pass
        for name, _ in procs:
            p = work / (name + ".log")
            if p.exists():
                text = p.read_text(encoding="utf-8", errors="replace")
                if text.strip() and (FAIL > 0):
                    print("--- %s (tail) ---" % p.name)
                    print(text[-3000:])
        print("\nИТОГ: PASS=%d FAIL=%d (logs: %s)" % (PASS, FAIL, work))
    return 1 if FAIL else 0


if __name__ == "__main__":
    sys.exit(main())
