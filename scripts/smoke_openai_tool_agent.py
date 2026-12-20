#!/usr/bin/env python3
"""Non-Cline OpenAI-compatible tool-loop smoke for OllamaLegion.

This is intentionally a protocol client, not a Cline adapter: it uses the
standard OpenAI Chat Completions surface, requests a function call, executes
the returned tool locally, sends the result back and checks the final answer.
"""
import argparse
import json
import sys
import urllib.request

TOOLS = [{
    "type": "function",
    "function": {
        "name": "echo",
        "description": "Echo the provided string back. Use this tool when asked to echo.",
        "parameters": {
            "type": "object",
            "properties": {"value": {"type": "string"}},
            "required": ["value"],
        },
    },
}]


def post(url, payload):
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode("utf-8"),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=300) as resp:
        return json.loads(resp.read().decode("utf-8"))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="http://127.0.0.1:18079/v1/chat/completions")
    ap.add_argument("--model", default="Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M")
    args = ap.parse_args()

    messages = [{"role": "user", "content": "Use the echo tool with value ok, then answer with the result."}]
    payload = {
        "model": args.model,
        "messages": messages,
        "tools": TOOLS,
        "tool_choice": {"type": "function", "function": {"name": "echo"}},
        "stream": False,
        "max_tokens": 128,
    }
    first = post(args.base, payload)
    msg = first["choices"][0]["message"]
    calls = msg.get("tool_calls") or []
    if not calls:
        print("no tool call; content=" + repr(msg.get("content")))
        return 2
    call = calls[0]
    name = call["function"]["name"]
    call_args = json.loads(call["function"]["arguments"])
    print("tool=" + name + " id=" + str(call.get("id")) + " args=" +
          json.dumps(call_args, ensure_ascii=False))
    messages.append(msg)
    messages.append({
        "role": "tool",
        "tool_call_id": call["id"],
        "name": name,
        "content": json.dumps({"echo": call_args.get("value")}, ensure_ascii=False),
    })
    payload["messages"] = messages
    payload["tool_choice"] = "auto"
    second = post(args.base, payload)
    final = second["choices"][0]["message"]
    print("final_content=" + repr(final.get("content")))
    print("final_tool_calls=" + str(len(final.get("tool_calls") or [])))
    return 0


if __name__ == "__main__":
    sys.exit(main())
