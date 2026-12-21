# Providers & Models

This document covers how to configure LLM providers and models in `phosphor.json`.

## Overview

Phosphor configuration has two main sections for LLM setup:

- **`providers`** — Defines API endpoints, authentication, and provider-specific settings
- **`models`** — Selects which model to use for "large" (primary) and "small" (fallback/title generation) tasks

```json
{
  "$schema": "https://raw.githubusercontent.com/hackafterdark/phosphor/main/schema.json",
  "providers": {
    "openai": {
      "api_key": "$OPENAI_API_KEY",
      "models": [{"id": "gpt-4o", "name": "GPT-4o"}]
    }
  },
  "models": {
    "large": {
      "model": "gpt-4o",
      "provider": "openai",
      "temperature": 0.7
    },
    "small": {
      "model": "gpt-4o-mini",
      "provider": "openai"
    }
  }
}
```

## Configuration Scopes

You can configure models either by editing the `phosphor.json` file (global or
workspace) or via the TUI.

When you use the model selection dialog (opened with `/` → "Switch Model" or
`Ctrl+L`), the selected model is saved to the **workspace‑local** configuration
file (`<project>/.phosphor/phosphor.json`) under the `models.large` or
`models.small` key.

The global configuration (`$XDG_CONFIG_HOME/phosphor/phosphor.json`, falling
back to `~/.config/phosphor/phosphor.json` — on Windows,
`%USERPROFILE%\.config\phosphor\phosphor.json`) can still be edited manually
and provides defaults for workspaces that do not have a local override.

Workspace‑scoped settings take precedence over global settings.

---

## Providers Configuration

The `providers` section defines each LLM provider you want to use. Each
provider is keyed by a unique ID (e.g., `"openai"`, `"anthropic"`, `"gb10"`).

### Provider Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | No | Unique identifier for the provider (used in `models.*.provider`) |
| `name` | string | No | Human-readable display name |
| `base_url` | string | No | API endpoint URL (defaults vary by provider type) |
| `type` | string | No | Provider API format: `openai`, `openai-compat`, `anthropic`, `gemini`, `azure`, `vertexai` (default: `openai`) |
| `api_key` | string | No | API key (supports `$VAR` environment variable expansion) |
| `disable` | bool | No | Set to `true` to disable the provider (default: `false`) |
| `system_prompt_prefix` | string | No | Custom prefix injected into system prompts |
| `tool_call_format` | string | No | How tool calls are elicited: `native` (default) or `xml` (for self-hosted parsers like vLLM) |
| `extra_headers` | object | No | Additional HTTP headers (values support `$VAR` expansion) |
| `extra_body` | object | No | Fields passed verbatim to OpenAI-compatible request bodies |
| `provider_options` | object | No | Provider-specific options (merged with model-level options) |
| `flat_rate` | bool | No | Skip cost tracking for subscription/flat-rate billing |
| `discover_models` | bool | No | Auto-discover models from `/v1/models` endpoint (default: `true`) |
| `models` | array | No | Explicit list of available models (if empty and `discover_models` is true, Phosphor auto-discovers) |

### OAuth login for subscription providers

Some providers authenticate with a subscription rather than an API key.
`phosphor login <platform>` runs the provider's OAuth device-code flow and
stores the resulting token as the provider's `api_key`, so it activates the
provider automatically:

```bash
phosphor login copilot   # GitHub Copilot
phosphor login xai       # xAI (Grok / SuperGrok subscription)
```

The matching `phosphor logout <platform>` clears the stored token. Tokens are
refreshed automatically at runtime.

> **Check the provider`s terms of service.** Using third-party clients like
> Phosphor against a subscription-backed provider is only as allowed as that
> provider`s current terms allow, and terms change. xAI and GitHub Copilot
> currently work through these login flows, but other providers (e.g. Google
> and Anthropic) explicitly restrict this type of usage with subscription
> accounts. Review the provider`s terms before relying on it and use these
> flows at your own discretion — continued use after a policy change could
> put your account at risk.

> **xAI routing and tier gating.** Subscription and API access are separate.
> `phosphor login xai` authenticates your Grok/X Premium or SuperGrok
> subscription and automatically routes requests through the Grok chat proxy
> (`cli-chat-proxy.grok.com/v1`), which bills against your subscription. The
> subscription catalog uses model ids such as `grok-4.5` and `grok-build`;
> select one of those in the model dialog. The proxy serves only its curated
> CLI/Build catalog; models outside it (e.g. the `grok-4.20-*` reasoning
> variants) are not subscription models and will fail with a `0/0` rate-limit
> error because the proxy hands them to the pay-as-you-go backend. The
> pay-as-you-go path (`api.x.ai/v1`, via `XAI_API_KEY`) is metered by API spend
> tier — a subscription account with no API spend returns `0/0` rate limits
> there. If login or a request is rejected (HTTP 403), run `phosphor logout xai`
> first, then set `XAI_API_KEY` — the stored OAuth token keeps requests on the
> subscription proxy, so the API key alone does not switch the route. The Switch
> Model dialog badges xAI models accordingly: with a
> subscription login, API-only models are marked `API-only`; with an API key,
> subscription-covered models are marked `Subscription`.
>
> The proxy enforces a minimum Grok CLI version. Phosphor reports your
> installed Grok CLI version (from `~/.grok/version.json`) when it is present
> and at or above the proxy's floor, and otherwise reports a maintained
> fallback version that carries headroom above the floor, so requests pass the
> gate. Phosphor's own version is never reported. If xAI later raises the
> floor, update the `minGrokClientVersion` and `defaultGrokClientVersion`
> constants.

### Model Entry Fields (`models[]`)

Each entry in a provider's `models` array may only carry the keys below —
they are the JSON tags of `catwalk.Model` / `catwalk.ModelOptions`, and any
other key is silently ignored. Manage them interactively with `/` →
**Manage Custom Providers**.

| Field | Type | Description |
|-------|------|-------------|
| `id` | string | Model id sent to the server |
| `name` | string | Display name |
| `cost_per_1m_in` / `cost_per_1m_out` | number | USD per 1M input/output tokens |
| `cost_per_1m_in_cached` / `cost_per_1m_out_cached` | number | USD per 1M cached tokens |
| `context_window` | integer | Total context length in tokens |
| `default_max_tokens` | integer | Default max output tokens |
| `can_reason` | bool | Model supports thinking/reasoning |
| `reasoning_levels` | string array | Reasoning effort levels offered by the model |
| `default_reasoning_effort` | string | Default reasoning effort |
| `supports_attachments` | bool | Model accepts image/file attachments (this is the correct key — not `supports_images`) |
| `options.temperature` | number | Default sampling temperature |
| `options.top_p` / `options.top_k` | number | Nucleus / top-k sampling |
| `options.frequency_penalty` / `options.presence_penalty` | number | Repetition penalties |
| `options.provider_options` | object | Passed through to the provider (e.g. `stop`, `repetition_penalty`, vendor extensions) |

**Worked example** (a self-hosted vLLM server on a dedicated box):

```json
{
  "providers": {
    "gx10-vllm": {
      "name": "GB10-vllm",
      "type": "openai-compat",
      "base_url": "http://gx10-f4d4:8888/v1",
      "api_key": "$GX10_API_KEY",
      "models": [
        {
          "id": "qwen3.8-flash-next",
          "name": "qwen3.8-flash-next",
          "context_window": 262144,
          "supports_attachments": true,
          "options": {
            "provider_options": {
              "repetition_penalty": 1.05
            }
          }
        }
      ]
    }
  }
}
```

The nesting above is exactly right: sampling knobs and server-specific
fields like stop sequences (`provider_options.stop`) belong under
`options`, while `context_window` and `supports_attachments` sit at the top
level of the model entry.

### Provider Types

| Type | Description | Examples |
|------|-------------|----------|
| `openai` | OpenAI native API (uses Responses API by default) | `openai`, `azure` |
| `anthropic` | Anthropic Messages API | `anthropic`, `bedrock` |
| `openai-compat` | OpenAI-compatible APIs (vLLM, llama.cpp, Ollama, etc.) | `vllm`, `ollama`, `litellm` |
| `gemini` | Google Gemini API | `google` |
| `azure` | Azure OpenAI Service | `azure` |
| `vertexai` | Google Vertex AI | `vertexai` |

### Examples

**OpenAI:**
```json
{
  "providers": {
    "openai": {
      "api_key": "$OPENAI_API_KEY",
      "models": [{"id": "gpt-4o", "name": "GPT-4o"}]
    }
  }
}
```

**Anthropic:**
```json
{
  "providers": {
    "anthropic": {
      "api_key": "$ANTHROPIC_API_KEY",
      "type": "anthropic",
      "models": [{"id": "claude-sonnet-4-20250514", "name": "Claude Sonnet 4"}]
    }
  }
}
```

**vLLM (OpenAI-compatible):**
```json
{
  "providers": {
    "gb10": {
      "base_url": "http://localhost:8000/v1",
      "type": "openai-compat",
      "tool_call_format": "xml",
      "models": [
        {"id": "ornith1.0-35b-nvfp4-mtp", "name": "Ornith 1.0 35B"}
      ]
    }
  }
}
```

**Ollama:**
```json
{
  "providers": {
    "ollama": {
      "base_url": "http://localhost:11434/v1",
      "type": "openai-compat",
      "discover_models": true
    }
  }
}
```

---

## Models Configuration

The `models` section selects which model to use for different tasks. Phosphor
uses two model slots:

- **`large`** — Primary model for coding, reasoning, and complex tasks
- **`small`** — Fallback model for title generation, quick responses, and sub-agents

If `small` is omitted, it falls back to the `large` model rather than
auto-selecting one from the provider catalog. Every consumer of the small
slot (title generation, summarization, `agentic_fetch`) uses the large model
until you pin `models.small` explicitly. A `models.small` whose provider or
model no longer resolves also falls back to `large`.

The list of providers and models offered in the model dialog is **not**
stored in your config: it comes from the [Catwalk](https://catwalk.charm.land)
catalog, fetched at runtime and cached alongside the global data config
(`%LOCALAPPDATA%\phosphor\providers.json` on Windows,
`~/.local/share/phosphor/providers.json` on Linux/macOS; override the source
with `CATWALK_URL`). A known provider appears in the dialog as soon as its
API key is available in your environment — that does **not** mean it is
selected. `phosphor.json` only pins or overrides choices; anything you don't
pin resolves against the catalog.

### Model Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `model` | string | Yes | Model ID as used by the provider API |
| `provider` | string | Yes | Provider ID matching a key in the `providers` section |
| `reasoning_effort` | string | No | Reasoning effort level: `low`, `medium`, `high` (OpenAI models) |
| `think` | bool | No | Enable thinking mode for Anthropic models |
| `enable_thinking` | string | No | `on`/`off` override of the `enable_thinking` chat template kwarg for openai-compatible models (llama.cpp, vLLM, ...); omitted leaves the provider default (on) |
| `max_tokens` | int64 | No | Maximum tokens for model responses (default: from provider catalog) |
| `temperature` | float64 | No | Sampling temperature (0-1, default: 1.0) |
| `top_p` | float64 | No | Nucleus sampling parameter (0-1, default: 1.0) |
| `top_k` | int64 | No | Top-k sampling parameter (-1 for all tokens) |
| `frequency_penalty` | float64 | No | Penalty for token frequency (-2.0 to 2.0) |
| `presence_penalty` | float64 | No | Penalty for token presence (-2.0 to 2.0) |
| `seed` | int64 | No | Random seed for deterministic sampling |
| `min_p` | float64 | No | Minimum probability relative to most likely token (0-1) |
| `repetition_penalty` | float64 | No | Penalty for repetition (>1 discourages repetition) |
| `stop` | array[string] | No | Sequences that halt generation |
| `top_logprobs` | int64 | No | Number of top log probabilities per token (0-20, OpenAI) |
| `max_thinking_tokens` | int64 | No | Max tokens for thinking/reasoning output |
| `provider_options` | object | No | Additional provider-specific options |

### Sampling Parameters

#### Standard Parameters (All Providers)

These parameters are supported by most providers via fantasy's native field support:

| Parameter | Type | Range | Default | Description |
|-----------|------|-------|---------|-------------|
| `temperature` | float64 | 0-1 | 1.0 | Controls randomness. Lower = more deterministic, higher = more random |
| `top_p` | float64 | 0-1 | 1.0 | Nucleus sampling: only consider tokens with cumulative probability ≤ top_p |
| `top_k` | int64 | -1 to ∞ | -1 | Only consider the top K tokens. -1 means all tokens |
| `frequency_penalty` | float64 | -2.0 to 2.0 | 0.0 | Penalizes tokens based on frequency in generated text |
| `presence_penalty` | float64 | -2.0 to 2.0 | 0.0 | Penalizes tokens based on whether they appear in text so far |
| `max_tokens` | int64 | 1 to 200,000 | Provider default | Maximum tokens in the response |

#### Extended Parameters (Provider-Specific)

These parameters are passed through `ProviderOptions` and mapped per-provider:

| Parameter | Type | Description | OpenAI | Anthropic | vLLM/Compat | Google | OpenRouter | Vercel |
|-----------|------|-------------|--------|-----------|-------------|--------|------------|--------|
| `seed` | int64 | Random seed for deterministic sampling | ✓ | — | ✓ | — | — | — |
| `min_p` | float64 | Minimum probability relative to most likely token (0-1) | — | — | ✓ | — | — | — |
| `repetition_penalty` | float64 | Penalty for tokens appearing in prompt+output (>1 discourages repetition) | — | — | ✓ | — | — | — |
| `stop` | array[string] | Sequences that stop generation | ✓ | — | ✓ | — | — | — |
| `top_logprobs` | int64 | Log probabilities of top N tokens per position (0-20) | ✓ | — | — | — | — | ✓ |
| `max_thinking_tokens` | int64 | Max tokens for thinking/reasoning | — | `thinking.budget_tokens` | `extra_body.thinking.max_tokens` | `thinking_config.thinking_budget` | `reasoning.max_tokens` | `reasoning.max_tokens` |

**Notes:**
- ✓ = Supported natively or via direct field mapping
- — = Not supported by this provider
- Parameters not natively supported by fantasy are passed through `extra_body` for openai-compat providers, which typically accept arbitrary fields.

#### Reasoning/Thinking Parameters

Different providers use different field names for reasoning control:

| Provider | Field Path | Values |
|----------|------------|--------|
| OpenAI | `reasoning_effort` | `none`, `minimal`, `low`, `medium`, `high`, `xhigh` |
| Anthropic | `effort` | `low`, `medium`, `high`, `xhigh`, `max` |
| Anthropic | `thinking.budget_tokens` | int64 (token count) |
| Google (Gemini 2+) | `thinking_config.thinking_budget` | int64 |
| Google (older) | `thinking_config.thinking_level` | `LOW`, `MEDIUM`, `HIGH`, `MINIMAL` |
| OpenRouter | `reasoning.enabled` + `reasoning.effort` | bool + effort level |
| Vercel | `reasoning.max_tokens` + `reasoning.effort` | int64 + effort level |
| vLLM/Compat | `extra_body.thinking.max_tokens` | int64 |
| vLLM/Compat | `reasoning_effort` | `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max` (passed through for models without catalog-declared reasoning levels, also injected into `chat_template_kwargs` for Jinja-based engines like llama.cpp/vLLM; engines that don't support the field ignore it) |
| vLLM/Compat | `enable_thinking` | `on`/`off` (sets `chat_template_kwargs.enable_thinking`, overriding the provider default of `true`; Jinja templates that don't reference the kwarg ignore it) |

---

## Model Discovery

When you configure a provider without explicit `models`, Phosphor
auto-discovers available models by calling the provider's `/v1/models`
endpoint (for OpenAI-compatible providers) or using embedded catalog data.

### Controlling Discovery

```json
{
  "providers": {
    "my-provider": {
      "discover_models": true,
      "models": []
    }
  }
}
```

To override discovered models:
```json
{
  "providers": {
    "my-provider": {
      "discover_models": true,
      "models": [
        {"id": "my-custom-model", "name": "My Custom Model"}
      ]
    }
  }
}
```

Discovered models are merged with your explicit list (your models take precedence).

### Enabling Attachments for Discovered Models

Auto-discovered models have **no attachment support by default** (the
`/v1/models` endpoint does not report vision capability). If a discovered
model is actually a vision model (e.g. `llava`), enable its attachments
with `discover_overrides`, keyed by model ID:

```json
{
  "providers": {
    "my-vllm": {
      "base_url": "http://localhost:8000/v1",
      "type": "openai-compat",
      "discover_models": true,
      "discover_overrides": {
        "llava-v1.6": {"supports_attachments": true}
      }
    }
  }
}
```

Overrides only apply to newly discovered models. Models you list explicitly
under `models` keep whatever `supports_attachments` you set there. When a
model without attachment support receives an image, Phosphor logs a warning
and (in the TUI) shows a notification instead of dropping it silently.

---

## Provider Options Merging

Options are merged from three sources in order of priority (lowest to highest):

1. **Catwalk catalog defaults** — Embedded model metadata from the provider catalog
2. **Provider-level `provider_options`** — Set in the `providers.*.provider_options` section
3. **Model-level `provider_options`** — Set in the `models.*.provider_options` section

Merging uses JSON merge semantics: nested objects are merged recursively, arrays are replaced.

### Example

```json
{
  "providers": {
    "openai": {
      "provider_options": {
        "service_tier": "auto",
        "metadata": {"project": "default"}
      }
    }
  },
  "models": {
    "large": {
      "model": "gpt-4o",
      "provider": "openai",
      "provider_options": {
        "metadata": {"project": "my-project"}
      }
    }
  }
}
```

Result for the large model:
```json
{
  "service_tier": "auto",
  "metadata": {"project": "my-project"}
}
```

---

## Extra Body (OpenAI-Compatible Providers)

The `extra_body` field in provider config passes arbitrary fields to
OpenAI-compatible API requests. This is useful for vLLM, llama.cpp, and other
self-hosted providers that support non-standard parameters.

**Important:** String values in `extra_body` are **not** shell-expanded —
they're passed verbatim as JSON.

### Example: vLLM with Custom Sampling

```json
{
  "providers": {
    "gb10": {
      "base_url": "http://localhost:8000/v1",
      "type": "openai-compat",
      "extra_body": {
        "ignore_eos": true,
        "n": 1
      }
    }
  },
  "models": {
    "large": {
      "model": "ornith1.0-35b-nvfp4-mtp",
      "provider": "gb10",
      "min_p": 0.05,
      "repetition_penalty": 1.1
    }
  }
}
```

The `min_p` and `repetition_penalty` from the model config are injected into
`extra_body` automatically.

---

## Tool Call Format

Controls how tool calls are elicited from models:

| Format | Description | Use Case |
|--------|-------------|----------|
| `native` (default) | Uses provider's native function-calling API | Most providers |
| `xml` | Injects system prompt instruction for `<tool_call>` text | vLLM, llama.cpp with custom parsers |

```json
{
  "providers": {
    "gb10": {
      "tool_call_format": "xml"
    }
  }
}
```

---

## Environment Variables

API keys and other sensitive values support `$VAR` expansion:

```json
{
  "providers": {
    "openai": {
      "api_key": "$OPENAI_API_KEY"
    }
  }
}
```

Shell commands are also supported:

```json
{
  "providers": {
    "openai": {
      "api_key": "$(cat ~/.secrets/openai-key)"
    }
  }
}
```

---

## Complete Example

```json
{
  "$schema": "https://raw.githubusercontent.com/hackafterdark/phosphor/main/schema.json",
  "providers": {
    "openai": {
      "api_key": "$OPENAI_API_KEY",
      "models": [
        {"id": "gpt-4o", "name": "GPT-4o"},
        {"id": "gpt-4o-mini", "name": "GPT-4o Mini"}
      ]
    },
    "anthropic": {
      "api_key": "$ANTHROPIC_API_KEY",
      "type": "anthropic",
      "models": [
        {"id": "claude-sonnet-4-20250514", "name": "Claude Sonnet 4"}
      ]
    },
    "gb10": {
      "base_url": "http://localhost:8000/v1",
      "type": "openai-compat",
      "tool_call_format": "xml",
      "models": [
        {"id": "ornith1.0-35b-nvfp4-mtp", "name": "Ornith 1.0 35B"}
      ]
    }
  },
  "models": {
    "large": {
      "model": "gpt-4o",
      "provider": "openai",
      "reasoning_effort": "medium",
      "temperature": 0.7,
      "top_p": 0.9,
      "max_tokens": 8192,
      "seed": 42
    },
    "small": {
      "model": "gpt-4o-mini",
      "provider": "openai",
      "temperature": 0.5
    }
  }
}
```

---

## Troubleshooting

### Model Not Found

If you configure a model that doesn't exist in the provider's catalog:
1. Check that `discover_models` is enabled (default: `true`)
2. Verify the model ID matches the provider's API
3. Explicitly list models in the provider config

### Sampling Parameters Not Applied

- **Native parameters** (`temperature`, `top_p`, etc.) work with all providers
- **Extended parameters** (`seed`, `min_p`, etc.) depend on fantasy's SDK wrapper
- **vLLM/compat providers** should work for most extended params via `extra_body`
- Test against your actual provider to confirm parameter support

### Thinking/Reasoning Not Working

- Ensure the model supports reasoning (check provider documentation)
- Use the correct field name for your provider (see Reasoning/Thinking Parameters table)
- Some providers require explicit `think: true` or `reasoning_effort` setting

---

## See Also

- [phosphor.json schema](https://raw.githubusercontent.com/hackafterdark/phosphor/main/schema.json)
- [VLLM Sampling Parameters](https://docs.vllm.ai/en/v0.6.5/dev/sampling_params.html)
- [OpenAI Chat API Reference](https://platform.openai.com/docs/api-reference/chat/create)
- [Anthropic Messages API](https://docs.anthropic.com/en/api/messages)
- [LOCAL_MODELS.md](LOCAL_MODELS.md) — OpenAI-compatible server setup
- [observability/LOGGING.md](../observability/LOGGING.md) — Logging configuration
