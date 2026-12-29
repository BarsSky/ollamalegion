#!/usr/bin/env python3
"""P-9 surface-fidelity matrix against a running native cppworker.

The same tools+think fixture is sent through Ollama non-stream/stream and
OpenAI Chat Completions non-stream/stream. Buffered and auto-stream paths are
balancer-owned; this script checks the native direct surfaces.
"""
from __future__ import annotations

import argparse
import json
import sys
import urllib.error
import urllib.request

FAILURES: list[str] = []


def check(condition: bool, message: str) -> None:
    print(("PASS  " if condition else "FAIL  ") + message)
    if not condition:
        FAILURES.append(message)


def post(base: str, path: str, token: str, body: dict, timeout: float = 180.0):
    req = urllib.request.Request(
        base.rstrip("/") + path,
        data=json.dumps(body).encode("utf-8"),
        headers={"Content-Type": "application/json", "X-API-Token": token},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            return response.status, response.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode("utf-8", "replace")


def parse_ndjson(raw: str):
    frames = []
    for line in raw.splitlines():
        if line.strip():
            try:
                frames.append(json.loads(line))
            except ValueError:
                pass
    return frames


def parse_sse(raw: str):
    frames = []
    for line in raw.splitlines():
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if not data or data == "[DONE]":
            continue
        try:
            frames.append(json.loads(data))
        except ValueError:
            pass
    return frames


def normalized_calls(calls):
    out = []
    for call in calls or []:
        fn = call.get("function") if isinstance(call, dict) else None
        if isinstance(fn, dict):
            name = fn.get("name")
            arguments = fn.get("arguments")
        else:
            name = call.get("name") if isinstance(call, dict) else None
            arguments = call.get("arguments") if isinstance(call, dict) else None
        if isinstance(arguments, str):
            try:
                arguments = json.loads(arguments)
            except ValueError:
                pass
        if isinstance(arguments, (dict, list)):
            arguments = json.dumps(arguments, sort_keys=True, ensure_ascii=False)
        out.append((name, arguments))
    return sorted(out, key=lambda item: (str(item[0]), str(item[1])))


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--url", required=True)
    parser.add_argument("--token", default="")
    parser.add_argument("--model", required=True)
    args = parser.parse_args()

    messages = [{"role": "user", "content": "Call echo with x=1."}]
    tools = [{
        "type": "function",
        "function": {
            "name": "echo",
            "description": "Echo one integer",
            "parameters": {
                "type": "object",
                "properties": {"x": {"type": "integer"}},
                "required": ["x"],
            },
        },
    }]
    ollama = {"model": args.model, "messages": messages, "tools": tools,
              "think": True, "temperature": 0, "max_tokens": 96}
    openai = {"model": args.model, "messages": messages, "tools": tools,
              "think": True, "temperature": 0, "max_tokens": 96}

    surfaces = {}
    status, raw = post(args.url, "/api/chat", args.token, {**ollama, "stream": False})
    check(status == 200, "ollama non-stream status")
    parsed = json.loads(raw) if raw else {}
    surfaces["ollama-nonstream"] = parsed.get("message", {})
    check(surfaces["ollama-nonstream"].get("role") == "assistant",
          "ollama non-stream assistant role")

    status, raw = post(args.url, "/api/chat", args.token, {**ollama, "stream": True})
    check(status == 200, "ollama stream status")
    frames = parse_ndjson(raw)
    tool_calls = []
    final_message = {}
    done = False
    for frame in frames:
        done = done or bool(frame.get("done"))
        message = frame.get("message") or {}
        if message:
            final_message = message
            tool_calls.extend(message.get("tool_calls") or [])
    surfaces["ollama-stream"] = {
        "role": final_message.get("role", "assistant"),
        "content": final_message.get("content", ""),
        "tool_calls": final_message.get("tool_calls") or tool_calls,
    }
    check(done, "ollama stream done frame")
    check(bool(surfaces["ollama-stream"]["tool_calls"]) or
          surfaces["ollama-stream"]["content"] is not None,
          "ollama stream assistant payload")

    status, raw = post(args.url, "/v1/chat/completions", args.token,
                       {**openai, "stream": False})
    check(status == 200, "openai non-stream status")
    parsed = json.loads(raw) if raw else {}
    choice = (parsed.get("choices") or [{}])[0]
    surfaces["openai-nonstream"] = choice.get("message", {})
    check(surfaces["openai-nonstream"].get("role") == "assistant",
          "openai non-stream assistant role")

    status, raw = post(args.url, "/v1/chat/completions", args.token,
                       {**openai, "stream": True})
    check(status == 200, "openai stream status")
    frames = parse_sse(raw)
    content = ""
    tool_calls = []
    role = None
    finish = None
    for frame in frames:
        for item in frame.get("choices") or []:
            delta = item.get("delta") or {}
            if delta.get("role"):
                role = delta["role"]
            if delta.get("content") is not None:
                content += str(delta["content"])
            tool_calls.extend(delta.get("tool_calls") or [])
            if item.get("finish_reason"):
                finish = item["finish_reason"]
    surfaces["openai-stream"] = {
        "role": role or "assistant",
        "content": content,
        "tool_calls": tool_calls,
        "finish_reason": finish,
    }
    check(bool(surfaces["openai-stream"]["tool_calls"]) or content != "",
          "openai stream assistant payload")
    check("[DONE]" in raw, "openai stream [DONE]")

    signatures = {}
    for name, surface in surfaces.items():
        check(isinstance(surface, dict) and
              (surface.get("content") is not None or surface.get("tool_calls")),
              f"{name} content/tool_calls present")
        check("role" in surface, f"{name} role present")
        signatures[name] = normalized_calls(surface.get("tool_calls"))
    check(len(set(tuple(map(tuple, value)) for value in signatures.values())) == 1,
          "tool call semantics identical across four surfaces")
    check(any(signatures.values()), "fixture produced at least one tool call")
    print("SIG  " + json.dumps(signatures, ensure_ascii=False, sort_keys=True))

    if FAILURES:
        print(f"SURFACE MATRIX FAILED: {len(FAILURES)} failure(s)")
        return 1
    print("SURFACE MATRIX PASSED")
    return 0


if __name__ == "__main__":
    sys.exit(main())
