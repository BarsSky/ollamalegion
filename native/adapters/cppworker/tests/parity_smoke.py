#!/usr/bin/env python3
"""Contract-level parity smoke: native cppworker vs the Docker/Go worker.

Both workers must already be running and have the selected model loaded.
The probe compares only documented/portable response structure; model text may
differ because backends, sampling defaults and template implementations differ.
"""
from __future__ import annotations

import argparse
import json
import sys
import urllib.error
import urllib.request

FAILURES: list[str] = []


def check(condition: bool, message: str) -> None:
    if condition:
        print(f"PASS  {message}")
    else:
        print(f"FAIL  {message}")
        FAILURES.append(message)


def request(base: str, method: str, path: str, token: str, body=None,
            timeout: float = 120.0):
    data = None
    headers = {"Accept": "application/json"}
    if token:
        headers["X-API-Token"] = token
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base.rstrip("/") + path, data=data,
                                 headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            raw = response.read()
            return response.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        raw = error.read()
        try:
            parsed = json.loads(raw) if raw else {}
        except ValueError:
            parsed = {"_raw": raw.decode("utf-8", "replace")}
        return error.code, parsed


def stream_ndjson(base: str, path: str, token: str, body):
    req = urllib.request.Request(
        base.rstrip("/") + path,
        data=json.dumps(body).encode("utf-8"),
        headers={"X-API-Token": token, "Content-Type": "application/json"},
        method="POST")
    try:
        with urllib.request.urlopen(req, timeout=180.0) as response:
            raw = response.read().decode("utf-8", "replace")
            status = response.status
    except urllib.error.HTTPError as error:
        raw = error.read().decode("utf-8", "replace")
        status = error.code
    frames = []
    for line in raw.splitlines():
        if not line.strip():
            continue
        try:
            frames.append(json.loads(line))
        except ValueError:
            pass
    return status, frames


def stream_sse(base: str, path: str, token: str, body):
    req = urllib.request.Request(
        base.rstrip("/") + path,
        data=json.dumps(body).encode("utf-8"),
        headers={"X-API-Token": token, "Content-Type": "application/json"},
        method="POST")
    try:
        with urllib.request.urlopen(req, timeout=180.0) as response:
            raw = response.read().decode("utf-8", "replace")
            status = response.status
    except urllib.error.HTTPError as error:
        raw = error.read().decode("utf-8", "replace")
        status = error.code
    frames = []
    done = False
    for event in raw.split("\n\n"):
        data_lines = [line[6:] for line in event.splitlines()
                      if line.startswith("data: ")]
        if not data_lines:
            continue
        payload = "\n".join(data_lines)
        if payload.strip() == "[DONE]":
            done = True
            continue
        try:
            frames.append(json.loads(payload))
        except ValueError:
            pass
    return status, frames, done


def require_ok(base: str, label: str, method: str, path: str, token: str,
               body=None, expected: int = 200, timeout: float = 120.0):
    status, payload = request(base, method, path, token, body, timeout)
    check(status == expected, f"{label}: HTTP {status} (expected {expected})")
    return payload


def has_types(obj, spec, label: str) -> None:
    for field, predicate in spec.items():
        check(field in obj and predicate(obj[field]),
              f"{label}: field '{field}' present with expected type")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--native-url", default="http://127.0.0.1:18231")
    parser.add_argument("--go-url", default="http://127.0.0.1:18230")
    parser.add_argument("--native-model", required=True)
    parser.add_argument("--go-model", default="")
    parser.add_argument("--native-only", action="store_true",
                        help="smoke only the native worker (no Go comparison)")
    parser.add_argument("--api-token", default="")
    parser.add_argument("--max-tokens", type=int, default=4)
    parser.add_argument("--with-tools", action="store_true",
                        help="also verify nonstream Ollama/OpenAI tool calls")
    args = parser.parse_args()

    sides = [("native", args.native_url, args.native_model)]
    if not args.native_only:
        if not args.go_model:
            parser.error("--go-model is required unless --native-only is used")
        sides.append(("go", args.go_url, args.go_model))

    for side, base, model in sides:
        require_ok(base, f"{side} /health", "GET", "/health", args.api_token)
        tags = require_ok(base, f"{side} /api/tags", "GET", "/api/tags",
                          args.api_token)
        names = [m.get("name") for m in tags.get("models", [])]
        check(model in names, f"{side} /api/tags lists model '{model}'")
        ps = require_ok(base, f"{side} /api/ps", "GET", "/api/ps",
                        args.api_token)
        check(any(m.get("name") == model for m in ps.get("models", [])),
              f"{side} /api/ps lists loaded model '{model}'")
        show = require_ok(base, f"{side} /api/show", "POST", "/api/show",
                          args.api_token, {"name": model})
        check(isinstance(show, dict) and show, f"{side} /api/show returns object")

    for side, base, model in sides:
        prompt = "Say hi in one word."
        generated = require_ok(base, f"{side} /api/generate", "POST",
                               "/api/generate", args.api_token,
                               {"model": model, "prompt": prompt,
                                "stream": False,
                                "max_tokens": args.max_tokens})
        has_types(generated, {
            "model": lambda v: isinstance(v, str),
            "response": lambda v: isinstance(v, str),
            "done": lambda v: v is True,
            "prompt_eval_count": lambda v: isinstance(v, int) and v > 0,
            "context": lambda v: isinstance(v, list),
            "tokens": lambda v: isinstance(v, int),
            "durationMs": lambda v: isinstance(v, int),
            "tokensPerSec": lambda v: isinstance(v, (int, float)),
        }, f"{side} /api/generate")
        for field in ("done_reason", "eval_count"):
            if field in generated:
                check(isinstance(generated[field], str) if field == "done_reason"
                      else isinstance(generated[field], int),
                      f"{side} /api/generate: optional {field} type")

        chat = require_ok(base, f"{side} /api/chat", "POST", "/api/chat",
                          args.api_token,
                          {"model": model,
                           "messages": [{"role": "user", "content": prompt}],
                           "stream": False,
                           "max_tokens": args.max_tokens})
        message = chat.get("message", {})
        check(isinstance(message.get("role"), str) and
              isinstance(message.get("content"), str),
              f"{side} /api/chat: message role/content strings")
        check(chat.get("done") is True and
              isinstance(chat.get("done_reason"), str),
              f"{side} /api/chat: done/done_reason")
        check(isinstance(chat.get("eval_count"), int) and
              chat.get("eval_count") > 0,
              f"{side} /api/chat: eval_count > 0")

        oai = require_ok(base, f"{side} /v1/chat/completions", "POST",
                         "/v1/chat/completions", args.api_token,
                         {"model": model,
                          "messages": [{"role": "user", "content": prompt}],
                          "stream": False,
                          "max_tokens": args.max_tokens})
        check(oai.get("object") == "chat.completion",
              f"{side} /v1/chat/completions: object")
        choices = oai.get("choices", [])
        if choices:
            check(isinstance(choices[0].get("message", {}).get("content"),
                             str),
                  f"{side} /v1/chat/completions: message content")
            check(choices[0].get("finish_reason") in ("stop", "length"),
                  f"{side} /v1/chat/completions: finish_reason")
        usage = oai.get("usage", {})
        check(all(isinstance(usage.get(k), int) and usage.get(k) >= 0
                  for k in ("prompt_tokens", "completion_tokens",
                            "total_tokens")),
              f"{side} /v1/chat/completions: usage ints")

        comp = require_ok(base, f"{side} /v1/completions", "POST",
                          "/v1/completions", args.api_token,
                          {"model": model, "prompt": prompt,
                           "stream": False, "max_tokens": args.max_tokens})
        check(comp.get("object") == "text_completion",
              f"{side} /v1/completions: object")
        cchoices = comp.get("choices", [])
        if cchoices:
            check(isinstance(cchoices[0].get("text"), str),
                  f"{side} /v1/completions: text")
            check(cchoices[0].get("finish_reason") in ("stop", "length"),
                  f"{side} /v1/completions: finish_reason")
        check(isinstance(comp.get("usage", {}).get("total_tokens"), int),
              f"{side} /v1/completions: usage total_tokens")

        status, chat_frames = stream_ndjson(
            base, "/api/chat", args.api_token,
            {"model": model,
             "messages": [{"role": "user", "content": prompt}],
             "stream": True, "max_tokens": args.max_tokens})
        check(status == 200 and len(chat_frames) >= 2,
              f"{side} streaming /api/chat: HTTP and frames")
        if chat_frames:
            first = chat_frames[0]
            last = chat_frames[-1]
            deltas = "".join(
                frame.get("message", {}).get("content", "")
                for frame in chat_frames[1:-1]
                if isinstance(frame.get("message", {}).get("content"), str))
            check(first.get("done") is False and
                  first.get("message", {}).get("content") == "",
                  f"{side} streaming /api/chat: initial empty frame")
            check(last.get("done") is True and
                  isinstance(last.get("done_reason"), str),
                  f"{side} streaming /api/chat: final done frame")
            check(last.get("message", {}).get("content") == deltas,
                  f"{side} streaming /api/chat: final content equals deltas")

        status, sse_frames, sse_done = stream_sse(
            base, "/v1/chat/completions", args.api_token,
            {"model": model,
             "messages": [{"role": "user", "content": prompt}],
             "stream": True, "max_tokens": args.max_tokens,
             "stream_options": {"include_usage": True}})
        check(status == 200 and sse_done and len(sse_frames) >= 3,
              f"{side} OpenAI SSE: HTTP, frames and [DONE]")
        usage_frames = [f for f in sse_frames if "usage" in f]
        finish_frames = [f for f in sse_frames
                         if isinstance(f.get("choices"), list) and f["choices"]
                         and f["choices"][0].get("finish_reason") is not None]
        check(len(usage_frames) == 1 and
              usage_frames[0].get("choices") == [] and
              isinstance(usage_frames[0].get("usage", {}).get("completion_tokens"), int),
              f"{side} OpenAI SSE: separate usage chunk")
        check(len(finish_frames) == 1 and
              isinstance(finish_frames[0].get("choices", [{}])[0].get("delta", {}), dict),
              f"{side} OpenAI SSE: finish chunk")
        check(not usage_frames or sse_frames.index(usage_frames[0]) >
              sse_frames.index(finish_frames[0]),
              f"{side} OpenAI SSE: usage follows finish")

        status, off_frames, off_done = stream_sse(
            base, "/v1/chat/completions", args.api_token,
            {"model": model,
             "messages": [{"role": "user", "content": prompt}],
             "stream": True, "max_tokens": args.max_tokens,
             "stream_options": {"include_usage": False}})
        check(status == 200 and off_done and
              not any("usage" in f for f in off_frames),
              f"{side} OpenAI SSE include_usage=false")

        tokenized = require_ok(base, f"{side} /api/tokenize", "POST",
                               "/api/tokenize", args.api_token,
                               {"model": model, "text": "hello"})
        check(isinstance(tokenized.get("tokens"), int) and
              tokenized.get("tokens") > 0,
              f"{side} /api/tokenize: tokens > 0")

    if args.with_tools:
        tools = [{
            "type": "function",
            "function": {
                "name": "get_weather",
                "description": "Get weather",
                "parameters": {
                    "type": "object",
                    "properties": {"city": {"type": "string"}},
                    "required": ["city"],
                },
            },
        }]
        tool_prompt = ("Call the get_weather tool for Paris. "
                       "Return only the tool call.")
        tool_max = max(args.max_tokens, 40)
        reasoning_with_tools = {}
        streaming_reasoning_with_tools = {}
        for side, base, model in sides:
            chat = require_ok(
                base, f"{side} tool /api/chat", "POST", "/api/chat",
                args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": False, "think": False, "max_tokens": tool_max,
                 "tools": tools},
                timeout=300.0)
            calls = chat.get("message", {}).get("tool_calls", [])
            check(chat.get("done_reason") == "tool_calls" and len(calls) >= 1,
                  f"{side} tool /api/chat: done_reason/tool_calls")
            if calls:
                function = calls[0].get("function", {})
                check(function.get("name") == "get_weather" and
                      isinstance(function.get("arguments"), dict) and
                      function["arguments"].get("city") == "Paris",
                      f"{side} tool /api/chat: function name/arguments")
                check(isinstance(calls[0].get("id"), str) and
                      calls[0].get("type") == "function",
                      f"{side} tool /api/chat: call id/type")
            check(chat.get("message", {}).get("content") in ("", None),
                  f"{side} tool /api/chat: no visible tool markup")

            oai = require_ok(
                base, f"{side} tool /v1/chat/completions", "POST",
                "/v1/chat/completions", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": False, "max_tokens": tool_max, "tools": tools},
                timeout=300.0)
            choices = oai.get("choices", [])
            if choices:
                check(choices[0].get("finish_reason") == "tool_calls",
                      f"{side} tool OpenAI: finish_reason")
                tcalls = choices[0].get("message", {}).get("tool_calls", [])
                check(len(tcalls) >= 1 and
                      isinstance(tcalls[0].get("function", {}).get("arguments"),
                                 str),
                      f"{side} tool OpenAI: tool_calls arguments string")
                if tcalls:
                    function = tcalls[0].get("function", {})
                    try:
                        arguments = json.loads(function.get("arguments", "{}"))
                    except ValueError:
                        arguments = {}
                    check(function.get("name") == "get_weather" and
                          arguments.get("city") == "Paris",
                          f"{side} tool OpenAI: function name/arguments")
                    check(choices[0].get("message", {}).get("content") in
                          ("", None),
                          f"{side} tool OpenAI: no visible tool markup")

            status, frames = stream_ndjson(
                base, "/api/chat", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": True, "think": False, "max_tokens": tool_max,
                 "tools": tools})
            check(status == 200 and len(frames) >= 2,
                  f"{side} streaming tool /api/chat: HTTP and frames")
            if frames:
                first = frames[0]
                last = frames[-1]
                check(first.get("done") is False and
                      first.get("message", {}).get("content") == "",
                      f"{side} streaming tool /api/chat: initial empty frame")
                tcalls = last.get("message", {}).get("tool_calls", [])
                check(last.get("done") is True and
                      last.get("done_reason") == "tool_calls" and
                      len(tcalls) >= 1,
                      f"{side} streaming tool /api/chat: final tool_calls")
                if tcalls:
                    function = tcalls[0].get("function", {})
                    check(function.get("name") == "get_weather" and
                          function.get("arguments", {}).get("city") == "Paris",
                          f"{side} streaming tool /api/chat: name/arguments")
                check(last.get("message", {}).get("content") == "",
                      f"{side} streaming tool /api/chat: final content empty")

            status, sse_frames, sse_done = stream_sse(
                base, "/v1/chat/completions", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": True, "max_tokens": tool_max, "tools": tools,
                 "stream_options": {"include_usage": True}})
            check(status == 200 and sse_done,
                  f"{side} streaming tool OpenAI: HTTP and [DONE]")
            tool_frames = [
                f for f in sse_frames
                if isinstance(f.get("choices"), list) and f["choices"] and
                isinstance(f["choices"][0].get("delta", {}), dict) and
                f["choices"][0].get("delta", {}).get("tool_calls")
            ]
            check(len(tool_frames) >= 1 and
                  tool_frames[0]["choices"][0].get("finish_reason") ==
                  "tool_calls",
                  f"{side} streaming tool OpenAI: tool_calls finish chunk")
            if tool_frames:
                tcalls = tool_frames[0]["choices"][0]["delta"]["tool_calls"]
                function = tcalls[0].get("function", {})
                try:
                    arguments = json.loads(function.get("arguments", "{}"))
                except ValueError:
                    arguments = {}
                check(function.get("name") == "get_weather" and
                      arguments.get("city") == "Paris",
                      f"{side} streaming tool OpenAI: name/arguments")
            sse_usage = [f for f in sse_frames
                         if isinstance(f.get("choices"), list) and
                         f["choices"] == [] and "usage" in f]
            check(len(sse_usage) == 1,
                  f"{side} streaming tool OpenAI: usage chunk")

            reasoning_probe = require_ok(
                base, f"{side} tool reasoning /api/chat", "POST",
                "/api/chat", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": False, "think": True, "max_tokens": tool_max,
                 "tools": tools},
                timeout=300.0)
            message = reasoning_probe.get("message", {})
            reasoning_with_tools[side] = bool(
                message.get("thinking") or message.get("reasoning"))
            oai_reasoning = require_ok(
                base, f"{side} tool reasoning /v1/chat/completions", "POST",
                "/v1/chat/completions", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": False, "think": True, "max_tokens": tool_max,
                 "tools": tools},
                timeout=300.0)
            choices = oai_reasoning.get("choices", [])
            oai_presence = bool(
                choices and
                choices[0].get("message", {}).get("reasoning_content"))
            check(reasoning_with_tools[side] == oai_presence,
                  f"{side} tools+reasoning field presence across surfaces")

            status, reasoning_frames = stream_ndjson(
                base, "/api/chat", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": True, "think": True, "max_tokens": tool_max,
                 "tools": tools})
            check(status == 200 and len(reasoning_frames) >= 2,
                  f"{side} streaming reasoning /api/chat: HTTP and frames")
            stream_presence = any(
                bool(frame.get("thinking") or frame.get("reasoning") or
                     frame.get("message", {}).get("thinking") or
                     frame.get("message", {}).get("reasoning"))
                for frame in reasoning_frames)
            status, reasoning_sse_frames, reasoning_done = stream_sse(
                base, "/v1/chat/completions", args.api_token,
                {"model": model,
                 "messages": [{"role": "user", "content": tool_prompt}],
                 "stream": True, "think": True, "max_tokens": tool_max,
                 "tools": tools,
                 "stream_options": {"include_usage": True}})
            check(status == 200 and reasoning_done,
                  f"{side} streaming reasoning OpenAI: HTTP and [DONE]")
            oai_stream_presence = any(
                isinstance(frame.get("choices"), list) and
                any(isinstance(choice.get("delta"), dict) and
                    bool(choice["delta"].get("reasoning_content") or
                         choice["delta"].get("thinking"))
                    for choice in frame["choices"])
                for frame in reasoning_sse_frames)
            check(stream_presence == oai_stream_presence,
                  f"{side} streaming tools+reasoning presence across surfaces")
            streaming_reasoning_with_tools[side] = stream_presence

        if not args.native_only:
            check(reasoning_with_tools.get("native") ==
                  reasoning_with_tools.get("go"),
                  "native/Go tools+reasoning field presence must agree")
            check(streaming_reasoning_with_tools.get("native") ==
                  streaming_reasoning_with_tools.get("go"),
                  "native/Go streaming tools+reasoning field presence must agree")

    print()
    if FAILURES:
        print(f"PARITY SMOKE FAILED: {len(FAILURES)} check(s)")
        return 1
    print("PARITY SMOKE PASSED")
    return 0


if __name__ == "__main__":
    sys.exit(main())
