#!/usr/bin/env python3
"""Check SGLang tolerance for phosphor's default chat_template_kwargs.

Phosphor always injects chat_template_kwargs = {preserve_thinking: true,
enable_thinking: true} for openai-compat providers. This probe sends the
baseline working payload (probe D4) plus exactly that.
"""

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


def run(label, payload):
    status, body, elapsed = post(payload)
    finish = None
    tcs = False
    err = None
    try:
        data = json.loads(body)
        if isinstance(data.get("error"), dict):
            err = data["error"].get("message")
        choice = data.get("choices", [{}])[0]
        finish = choice.get("finish_reason")
        tcs = bool((choice.get("message") or {}).get("tool_calls"))
    except Exception:
        pass
    print(f"[{label}] http={status} {elapsed:.1f}s finish={finish} tool_calls={tcs}")
    if err:
        print(f"  error={err}")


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
    base = {
        "model": MODEL,
        "messages": [
            {"role": "system", "content": "You are a helpful assistant."},
            {"role": "user", "content": "What is the weather in Paris right now?"},
        ],
        "max_tokens": 8192,
        "temperature": 0.3,
        "tools": tools,
    }
    run("D5 default-kwargs", {**base,
        "chat_template_kwargs": {"preserve_thinking": True, "enable_thinking": True}})
    run("D6 enable-think-only", {**base,
        "chat_template_kwargs": {"enable_thinking": True}})


if __name__ == "__main__":
    main()
