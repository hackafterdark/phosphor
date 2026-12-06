#!/usr/bin/env python3
"""Probe with the EXACT payload shape Phosphor sends for this arm.

Phosphor (openai-compat path, uncataloged model, reasoning_effort set) sends:
  - top-level "reasoning_effort"
  - "chat_template_kwargs": {preserve_thinking, enable_thinking, reasoning_effort}
This probe checks the SGLang endpoint tolerates that exact shape and still
returns native tool_calls.
"""

import json
import time
import urllib.request

BASE = "http://192.168.0.200:8888/v1"
MODEL = "qwen3.8-27b-sglang"


def post(path, payload, timeout=300):
    req = urllib.request.Request(
        BASE + path,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    t0 = time.time()
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            body = resp.read().decode()
            status = resp.status
    except urllib.error.HTTPError as e:
        status = e.code
        body = e.read().decode()
    except Exception as exc:
        status = -1
        body = repr(exc)
    return status, body, time.time() - t0


def main():
    tools = [
        {
            "type": "function",
            "function": {
                "name": "get_weather",
                "description": "Get the current weather for a city.",
                "parameters": {
                    "type": "object",
                    "properties": {"city": {"type": "string"}},
                    "required": ["city"],
                },
            },
        }
    ]

    # D: exact phosphor shape (kwargs + top-level reasoning_effort)
    payload_d = {
        "model": MODEL,
        "messages": [
            {"role": "system", "content": "You are a helpful assistant."},
            {"role": "user", "content": "What is the weather in Paris right now?"},
        ],
        "max_tokens": 8192,
        "temperature": 0.3,
        "reasoning_effort": "high",
        "chat_template_kwargs": {
            "preserve_thinking": True,
            "enable_thinking": True,
            "reasoning_effort": "high",
        },
        "tools": tools,
    }
    status, body, elapsed = post("/chat/completions", payload_d)
    print(f"[D phosphor-shape] http={status} {elapsed:.1f}s")
    try:
        data = json.loads(body)
        choice = (data.get("choices") or [{}])[0]
        msg = choice.get("message") or {}
        print("  finish=", choice.get("finish_reason"))
        print("  usage=", data.get("usage"))
        print("  content=", json.dumps(msg.get("content"))[:300])
        print("  reasoning_len=", len(msg.get("reasoning_content") or ""))
        print("  tool_calls=", json.dumps(msg.get("tool_calls"))[:500])
    except Exception:
        print("  body=", body[:800])


if __name__ == "__main__":
    main()
