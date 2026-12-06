#!/usr/bin/env python3
"""Isolate which field in the phosphor payload shape trips SGLang."""

import json
import time
import urllib.error
import urllib.request

BASE = "http://192.168.0.200:8888/v1"
MODEL = "qwen3.8-27b-sglang"


def post(payload, timeout=300):
    req = urllib.request.Request(
        BASE + "/chat/completions",
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    t0 = time.time()
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read().decode(), time.time() - t0
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(), time.time() - t0
    except Exception as exc:
        return -1, repr(exc), time.time() - t0


TOOLS = [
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


def base():
    return {
        "model": MODEL,
        "messages": [
            {"role": "system", "content": "You are a helpful assistant."},
            {"role": "user", "content": "What is the weather in Paris right now?"},
        ],
        "max_tokens": 8192,
        "temperature": 0.3,
        "tools": TOOLS,
    }


def run(label, payload):
    status, body, elapsed = post(payload)
    err = None
    msg = None
    try:
        data = json.loads(body)
        if isinstance(data.get("error"), dict):
            err = data["error"].get("message")
        choice = (data.get("choices") or [{}])[0]
        msg = (choice.get("message") or {})
    except Exception:
        pass
    finish = None
    try:
        finish = json.loads(body).get("choices", [{}])[0].get("finish_reason")
    except Exception:
        pass
    extra = f" finish={finish}" if finish else ""
    extra += f" tool_calls={bool(msg.get('tool_calls'))}" if msg else ""
    print(f"[{label}] http={status} {elapsed:.1f}s{extra}")
    if status != 200:
        print(f"  error={err or body[:400]}")


def main():
    run("D1 no-top-level-effort", {**base(),
        "chat_template_kwargs": {"preserve_thinking": True, "enable_thinking": True, "reasoning_effort": "high"}})
    run("D2 kwargs-no-effort", {**base(),
        "reasoning_effort": "high",
        "chat_template_kwargs": {"preserve_thinking": True, "enable_thinking": True}})
    run("D3 top-level-only", {**base(), "reasoning_effort": "high"})
    run("D4 no-reasoning", {**base()})


if __name__ == "__main__":
    main()
