#!/usr/bin/env python3
"""Standalone non-Cline developer-agent client for OllamaLegion.

It speaks the OpenAI Chat Completions surface, executes a small local toolset
(read_file/write_file/list_files/run_command), and performs a real development
task in a fresh workspace. It is intentionally independent from Cline and from
the balancer/worker code, so it can be used to inspect model/tool behavior,
reasoning-mode effects and prompt-level hints from the client side.

Example:
  python scripts/dev_agent_client.py --reasoning none --out artifacts/run-none.json
  python scripts/dev_agent_client.py --reasoning high --out artifacts/run-high.json
"""
import argparse
import json
import os
import pathlib
import socket
import subprocess
import sys
import time
import urllib.request

DEFAULT_BASE = "http://127.0.0.1:18079/v1/chat/completions"
DEFAULT_MODEL = "Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M"
DEFAULT_TASK = (
    "Create a small Python module in this workspace:\n"
    "1. write calc.py with add(a, b) and mul(a, b);\n"
    "2. write test_calc.py with unittest tests for both functions;\n"
    "3. run `python -m unittest -v` and fix any failures;\n"
    "4. finish with a short summary.\n"
    "Use the provided tools; do not only describe files in chat."
)

SYSTEM_PROMPT = """You are a careful coding agent working in a sandboxed workspace.
Use the provided tools to inspect and modify files. Do not put file contents in chat
when a write_file call is appropriate.
On Windows the shell is PowerShell; commands run in the workspace root.
If a tool succeeds with an empty result, do not assume the call failed and do not
repeat the same call unchanged. Do not repeat an identical tool call.
When the task is done, run the verification command and answer briefly."""

TOOLS = [
    {
        "type": "function",
        "function": {
            "name": "read_file",
            "description": "Read a text file from the workspace.",
            "parameters": {
                "type": "object",
                "properties": {"path": {"type": "string"}},
                "required": ["path"],
                "additionalProperties": False,
            },
        },
    },
    {
        "type": "function",
        "function": {
            "name": "write_file",
            "description": "Create or overwrite a text file in the workspace.",
            "parameters": {
                "type": "object",
                "properties": {
                    "path": {"type": "string"},
                    "content": {"type": "string"},
                },
                "required": ["path", "content"],
                "additionalProperties": False,
            },
        },
    },
    {
        "type": "function",
        "function": {
            "name": "list_files",
            "description": "List files in the workspace (relative paths).",
            "parameters": {
                "type": "object",
                "properties": {"path": {"type": "string", "default": "."}},
                "additionalProperties": False,
            },
        },
    },
    {
        "type": "function",
        "function": {
            "name": "run_command",
            "description": "Run a command in the workspace root and return exit code/stdout/stderr.",
            "parameters": {
                "type": "object",
                "properties": {"command": {"type": "string"}},
                "required": ["command"],
                "additionalProperties": False,
            },
        },
    },
]


def now_iso():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def safe_path(workspace, raw):
    p = pathlib.Path(raw)
    if p.is_absolute():
        raise ValueError("absolute paths are not allowed")
    target = (workspace / p).resolve()
    root = workspace.resolve()
    if target != root and root not in target.parents:
        raise ValueError("path escapes workspace")
    return target


def json_tool_result(payload):
    return json.dumps(payload, ensure_ascii=False)


def execute_tool(workspace, name, args):
    if not isinstance(args, dict):
        return {"success": False, "error": "arguments must be an object"}
    try:
        if name == "read_file":
            target = safe_path(workspace, str(args.get("path", "")))
            if not target.is_file():
                return {"success": False, "error": "file not found", "path": str(target.relative_to(workspace))}
            return {"success": True, "path": str(target.relative_to(workspace)), "content": target.read_text(encoding="utf-8")}
        if name == "write_file":
            target = safe_path(workspace, str(args.get("path", "")))
            content = args.get("content")
            if not isinstance(content, str):
                return {"success": False, "error": "content must be a string"}
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content, encoding="utf-8")
            return {"success": True, "path": str(target.relative_to(workspace)), "bytes": len(content.encode("utf-8"))}
        if name == "list_files":
            target = safe_path(workspace, str(args.get("path", ".")))
            if not target.exists():
                return {"success": True, "files": []}
            files = sorted(str(p.relative_to(workspace)) for p in target.rglob("*") if p.is_file())
            return {"success": True, "files": files}
        if name == "run_command":
            command = args.get("command")
            if not isinstance(command, str) or not command.strip():
                return {"success": False, "error": "command is required"}
            if os.name == "nt":
                argv = ["powershell", "-NoProfile", "-NonInteractive", "-Command", command]
            else:
                argv = command
            proc = subprocess.run(
                argv,
                cwd=str(workspace),
                capture_output=True,
                text=True,
                timeout=60,
                shell=(os.name != "nt"),
            )
            out = (proc.stdout or "") + (proc.stderr or "")
            return {
                "success": proc.returncode == 0,
                "exit_code": proc.returncode,
                "result": out.strip(),
                "stdout": proc.stdout,
                "stderr": proc.stderr,
            }
        return {"success": False, "error": "unknown tool: " + name}
    except Exception as exc:
        return {"success": False, "error": str(exc)}


def post_json(url, payload, timeout=360):
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode("utf-8"),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode("utf-8"))


def run(args):
    workspace = pathlib.Path(args.workspace).resolve()
    workspace.mkdir(parents=True, exist_ok=True)
    messages = [
        {"role": "system", "content": SYSTEM_PROMPT},
        {"role": "user", "content": args.task},
    ]
    steps = []
    seen = {}
    final_message = None
    stop_reason = "max_steps"
    started = time.time()
    for step in range(1, args.max_steps + 1):
        payload = {
            "model": args.model,
            "messages": messages,
            "tools": TOOLS,
            "tool_choice": "auto",
            "stream": False,
            "max_tokens": args.max_tokens,
        }
        if args.reasoning and args.reasoning != "default":
            payload["reasoning_effort"] = args.reasoning
        t0 = time.time()
        try:
            resp = post_json(args.base, payload, timeout=args.timeout)
        except Exception as exc:
            stop_reason = "http_error"
            steps.append({"step": step, "error": str(exc), "elapsed_sec": round(time.time() - t0, 1)})
            break
        elapsed = round(time.time() - t0, 1)
        if step == 1 and elapsed > 30:
            print(f"first response took {elapsed}s (model load?)", flush=True)
        choice = ((resp.get("choices") or [{}])[0])
        msg = choice.get("message") or {}
        tool_calls = msg.get("tool_calls") or []
        step_log = {
            "step": step,
            "elapsed_sec": elapsed,
            "finish_reason": choice.get("finish_reason"),
            "content": msg.get("content") or "",
            "reasoning_content": msg.get("reasoning_content") or "",
            "tool_calls": tool_calls,
            "usage": resp.get("usage"),
        }
        steps.append(step_log)
        print(f"step {step}: finish={step_log['finish_reason']} content={len(step_log['content'])} reasoning={len(step_log['reasoning_content'])} calls={[tc.get('function',{}).get('name') for tc in tool_calls]}", flush=True)
        if not tool_calls:
            final_message = msg
            stop_reason = "final"
            break
        messages.append(msg)
        for call in tool_calls:
            fn = call.get("function") or {}
            name = fn.get("name") or ""
            raw_args = fn.get("arguments") or "{}"
            try:
                parsed_args = json.loads(raw_args) if isinstance(raw_args, str) else raw_args
            except Exception as exc:
                parsed_args = {}
                result = {"success": False, "error": "invalid tool arguments JSON: " + str(exc)}
            else:
                signature = name + ":" + json.dumps(parsed_args, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
                seen[signature] = seen.get(signature, 0) + 1
                if seen[signature] > args.duplicate_limit:
                    result = {"success": False, "error": f"client stopped repeated call (seen {seen[signature]} times)"}
                    stop_reason = "duplicate_tool_call"
                else:
                    result = execute_tool(workspace, name, parsed_args)
            step_log.setdefault("tool_results", []).append({"name": name, "arguments": parsed_args, "result": result})
            messages.append({
                "role": "tool",
                "tool_call_id": call.get("id") or "",
                "name": name,
                "content": json_tool_result(result),
            })
            print(f"  tool {name} -> success={result.get('success')} bytes={len(json_tool_result(result))}", flush=True)
        if stop_reason == "duplicate_tool_call":
            break

    files = sorted(str(p.relative_to(workspace)) for p in workspace.rglob("*") if p.is_file())
    verification = execute_tool(workspace, "run_command", {"command": "python -m unittest -v"}) if args.verify else None
    transcript = {
        "started_at": now_iso(),
        "base": args.base,
        "model": args.model,
        "reasoning_effort": args.reasoning,
        "task": args.task,
        "workspace": str(workspace),
        "stop_reason": stop_reason,
        "elapsed_sec": round(time.time() - started, 1),
        "steps": steps,
        "messages": messages,
        "files": files,
        "verification": verification,
        "final_content": (final_message or {}).get("content") if final_message else None,
    }
    out = pathlib.Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(transcript, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"stop={stop_reason} steps={len(steps)} files={files} out={out}", flush=True)
    if verification:
        print("verification exit=" + str(verification.get("exit_code")) + " result=" + str(verification.get("result", ""))[-300:], flush=True)
    return 0 if stop_reason == "final" and (not verification or verification.get("success")) else 1


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default=DEFAULT_BASE)
    ap.add_argument("--model", default=DEFAULT_MODEL)
    ap.add_argument("--workspace", default="")
    ap.add_argument("--out", default="artifacts/dev-agent-run.json")
    ap.add_argument("--task", default=DEFAULT_TASK)
    ap.add_argument("--reasoning", default="none", choices=["default", "none", "minimal", "low", "medium", "high"])
    ap.add_argument("--max-steps", type=int, default=12)
    ap.add_argument("--max-tokens", type=int, default=2048)
    ap.add_argument("--duplicate-limit", type=int, default=3)
    ap.add_argument("--timeout", type=int, default=360)
    ap.add_argument("--no-verify", dest="verify", action="store_false", default=True)
    args = ap.parse_args()
    if not args.workspace:
        args.workspace = f"artifacts/dev-agent-{time.strftime('%Y%m%d-%H%M%S')}"
    sys.exit(run(args))


if __name__ == "__main__":
    main()
