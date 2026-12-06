#!/usr/bin/env python3
"""Probe whether the GB10-sglang endpoint serves native OpenAI tool_calls.

Sends a few chat completions to http://192.168.0.200:8888/v1 with generous
max_tokens and (where supported) thinking disabled, then reports whether
responses carry tool_calls, plain content, and which finish_reason fired.
"""

import json
import sys
import time
import urllib.request

BASE = "http://192.168.0.200:8888/v1"


def post(path, payload, timeout=120):
    req = urllib.request.Request(
        BASE + path,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return resp.status, json.loads(resp.read().decode())


def get(path, timeout=30):
    with urllib.request.urlopen(BASE + path, timeout=timeout) as resp:
        return resp.status, json.loads(resp.read().decode())


def show(label, payload, **kw):
    t0 = time.time()
    try:
        status, data = post("/chat/completions", payload, **kw)
    except Exception as exc:  # noqa: BLE001 - report and move on
        print(f"[{label}] ERROR {exc}")
        return
    msg = (data.get("choices") or [{}])[0].get("message") or {}
    usage = data.get("usage") or {}
    finish = (data.get("choices") or [{}])[0].get("finish_reason")
    content = msg.get("content")
    tool_calls = msg.get("tool_calls")
    reasoning = (msg.get("reasoning_content") or "")
    print(f"[{label}] http={status} {time.time() - t0:.1f}s finish={finish}")
    print(f"  usage={usage}")
    print(f"  content={json.dumps(content)[:400]!r}")
    print(f"  reasoning_len={len(reasoning)}")
    if tool_calls:
        for tc in tool_calls:
            fn = tc.get("function") or {}
            print(f"  tool_call name={fn.get('name')!r} args={fn.get('arguments')!r}")
    else:
        print("  tool_calls=None")


def main():
    status, models = get("/models")
    print(f"models http={status} ids={[m.get('id') for m in models.get('data', [])]}")

    model = "qwen3.8-27b-sglang"
    thinking_off = {"chat_template_kwargs": {"enable_thinking": False}}

    # A: plain completion, thinking off - does the model emit content at all?
    show(
        "A plain/no-thinking",
        {
            "model": model,
            "messages": [{"role": "user", "content": "What is 2+2? Reply with just the number."}],
            "max_tokens": 8192,
            "temperature": 0,
            **thinking_off,
        },
    )

    # B: tools, thinking off - do native tool_calls arrive?
    tools_payload = {
        "model": model,
        "messages": [
            {
                "role": "system",
                "content": "You are a helpful assistant. Use tools when asked.",
            },
            {"role": "user", "content": "What is the weather in Paris right now?"},
        ],
        "max_tokens": 8192,
        "temperature": 0,
        "tools": [
            {
                "type": "function",
                "function": {
                    "name": "get_weather",
                    "description": "Get the current weather for a city.",
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "city": {"type": "string", "description": "City name"},
                        },
                        "required": ["city"],
                    },
                },
            }
        ],
        **thinking_off,
    }
    show("B tools/no-thinking", tools_payload)

    # C: same as B but with thinking enabled (endpoint default) and small budget,
    # to see how thinking interacts with tool calling.
    show("C tools/thinking/small-budget", {**tools_payload, "max_tokens": 2048})


if __name__ == "__main__":
    sys.exit(main())
