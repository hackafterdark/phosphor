package config

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/hackafterdark/phosphor/internal/home"
	"github.com/hackafterdark/phosphor/internal/log"
	"github.com/hackafterdark/phosphor/internal/oauth"
	"github.com/hackafterdark/phosphor/internal/oauth/copilot"
	"github.com/hackafterdark/phosphor/pkg/csync"
	"github.com/hackafterdark/phosphor/pkg/sandbox"
	"github.com/invopop/jsonschema"
)

const (
	appName              = "phosphor"
	defaultDataDirectory = ".phosphor"
	defaultInitializeAs  = "AGENTS.md"
)

var defaultContextPaths = []string{
	".github/copilot-instructions.md",
	".cursorrules",
	".cursor/rules/",
	"CLAUDE.md",
	"CLAUDE.local.md",
	"GEMINI.md",
	"gemini.md",
	"phosphor.md",
	"phosphor.local.md",
	"Phosphor.md",
	"Phosphor.local.md",
	"PHOSPHOR.md",
	"PHOSPHOR.local.md",
	"AGENTS.md",
	"agents.md",
	"Agents.md",
}

type SelectedModelType string

// String returns the string representation of the [SelectedModelType].
func (s SelectedModelType) String() string {
	return string(s)
}

const (
	SelectedModelTypeLarge SelectedModelType = "large"
	SelectedModelTypeSmall SelectedModelType = "small"
)

const (
	AgentSystem string = "system"
	AgentTask   string = "task"
)

type SelectedModel struct {
	// The model id as used by the provider API.
	// Required.
	Model string `json:"model" jsonschema:"required,description=The model ID as used by the provider API,example=gpt-4o"`
	// The model provider, same as the key/id used in the providers config.
	// Required.
	Provider string `json:"provider" jsonschema:"required,description=The model provider ID that matches a key in the providers config,example=openai"`

	// Only used by models that use the openai provider and need this set.
	ReasoningEffort string `json:"reasoning_effort,omitempty" jsonschema:"description=Reasoning effort level for OpenAI models that support it,enum=low,enum=medium,enum=high"`

	// Used by anthropic models that can reason to indicate if the model should think.
	Think bool `json:"think,omitempty" jsonschema:"description=Enable thinking mode for Anthropic models that support reasoning"`

	// EnableThinking overrides the enable_thinking chat template kwarg
	// for openai-compatible providers (llama.cpp, vLLM, SGLang, ...).
	// "on" or "off"; empty leaves the provider policy default in place.
	EnableThinking string `json:"enable_thinking,omitempty" jsonschema:"description=Override the enable_thinking template kwarg for openai-compatible models,enum=on,enum=off"`

	// Overrides the default model configuration.
	MaxTokens        int64    `json:"max_tokens,omitempty" jsonschema:"description=Maximum number of tokens for model responses,maximum=200000,example=4096"`
	Temperature      *float64 `json:"temperature,omitempty" jsonschema:"description=Sampling temperature,minimum=0,maximum=1,example=0.7"`
	TopP             *float64 `json:"top_p,omitempty" jsonschema:"description=Top-p (nucleus) sampling parameter,minimum=0,maximum=1,example=0.9"`
	TopK             *int64   `json:"top_k,omitempty" jsonschema:"description=Top-k sampling parameter"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty" jsonschema:"description=Frequency penalty to reduce repetition"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty" jsonschema:"description=Presence penalty to increase topic diversity"`

	// Seed is the random seed for deterministic sampling. Supported by
	// OpenAI and some openai-compatible providers (e.g. vLLM).
	Seed *int64 `json:"seed,omitempty" jsonschema:"description=Random seed for deterministic sampling"`

	// MinP filters tokens whose probability is below min_p relative to
	// the most likely token. Supported by vLLM and some openai-compatible
	// providers.
	MinP *float64 `json:"min_p,omitempty" jsonschema:"description=Minimum probability relative to most likely token,minimum=0,maximum=1"`

	// RepetitionPenalty penalizes tokens based on whether they appear in
	// the prompt and generated text so far (values > 1 encourage new
	// tokens). Supported by vLLM and some openai-compatible providers.
	RepetitionPenalty *float64 `json:"repetition_penalty,omitempty" jsonschema:"description=Repetition penalty (>1 discourages repetition)"`

	// Stop is a list of sequences that stop generation when produced.
	// Supported by OpenAI and some openai-compatible providers.
	Stop []string `json:"stop,omitempty" jsonschema:"description=Stop sequences that halt generation"`

	// TopLogProbs returns the log probabilities of the top N most likely
	// tokens at each position. Requires logprobs:true on OpenAI.
	TopLogProbs *int64 `json:"top_logprobs,omitempty" jsonschema:"description=Number of top log probabilities to return per token (0-20)"`

	// MaxThinkingTokens sets the maximum number of tokens allocated to
	// thinking/reasoning. Maps to Anthropic's thinking.budget_tokens,
	// Google's thinking_config.thinking_budget, and vLLM's max_tokens for
	// thinking.
	MaxThinkingTokens *int64 `json:"max_thinking_tokens,omitempty" jsonschema:"description=Maximum tokens for thinking/reasoning output"`

	// Override provider specific options.
	ProviderOptions map[string]any `json:"provider_options,omitempty" jsonschema:"description=Additional provider-specific options for the model"`
}

// Tool call format values for [ProviderConfig.ToolCallFormat].
const (
	ToolCallFormatNative = "native"
	ToolCallFormatXML    = "xml"
)

type ProviderConfig struct {
	// The provider's id.
	ID string `json:"id,omitempty" jsonschema:"description=Unique identifier for the provider,example=openai"`
	// The provider's name, used for display purposes.
	Name string `json:"name,omitempty" jsonschema:"description=Human-readable name for the provider,example=OpenAI"`
	// The provider's API endpoint.
	BaseURL string `json:"base_url,omitempty" jsonschema:"description=Base URL for the provider's API,format=uri,example=https://api.openai.com/v1"`
	// The provider type, e.g. "openai", "anthropic", etc. if empty it defaults to openai.
	Type catwalk.Type `json:"type,omitempty" jsonschema:"description=Provider type that determines the API format,enum=openai,enum=openai-compat,enum=anthropic,enum=gemini,enum=azure,enum=vertexai,default=openai"`
	// The provider's API key.
	APIKey string `json:"api_key,omitempty" jsonschema:"description=API key for authentication with the provider,example=$OPENAI_API_KEY"`
	// The original API key template before resolution (for re-resolution on auth errors).
	APIKeyTemplate string `json:"-"`
	// OAuthToken for providers that use OAuth2 authentication.
	OAuthToken *oauth.Token `json:"oauth,omitempty" jsonschema:"description=OAuth2 token for authentication with the provider"`
	// Marks the provider as disabled.
	Disable bool `json:"disable,omitempty" jsonschema:"description=Whether this provider is disabled,default=false"`

	// Custom system prompt prefix.
	SystemPromptPrefix string `json:"system_prompt_prefix,omitempty" jsonschema:"description=Custom prefix to add to system prompts for this provider"`

	// ToolCallFormat controls how tool calls are elicited from models on
	// this provider. "native" (default) relies on the provider's native
	// function-calling API. "xml" injects a system-prompt instruction
	// telling the model to emit tool calls as <tool_call>...</tool_call>
	// text, for self-hosted stacks (e.g. vLLM/llama.cpp) whose server-side
	// parser expects that format.
	ToolCallFormat string `json:"tool_call_format,omitempty" jsonschema:"description=How tool calls are elicited: native uses the provider's function-calling API; xml injects a <tool_call> text instruction for self-hosted parsers,enum=native,enum=xml,default=native"`

	// Extra headers to send with each request to the provider. Values
	// run through shell expansion at config-load time, so $VAR and
	// $(cmd) work the same way they do in MCP headers. A header whose
	// value resolves to the empty string (unset bare $VAR under
	// lenient nounset, $(echo), or literal "") is omitted from the
	// outgoing request rather than sent as "Header:".
	ExtraHeaders map[string]string `json:"extra_headers,omitempty" jsonschema:"description=Additional HTTP headers to send with requests"`
	// ExtraBody is merged verbatim into OpenAI-compatible request
	// bodies. String values are NOT shell-expanded: this is a plain
	// JSON passthrough so that arbitrary provider-extension fields
	// (numbers, nested objects, booleans) round-trip without a
	// recursive walker guessing at intent. If you need an env-var-
	// driven value at request time, put it in extra_headers, or in
	// the provider's top-level api_key / base_url, all of which do
	// expand.
	ExtraBody map[string]any `json:"extra_body,omitempty" jsonschema:"description=Additional fields to include in request bodies\\, only works with openai-compatible providers"`

	ProviderOptions map[string]any `json:"provider_options,omitempty" jsonschema:"description=Additional provider-specific options for this provider"`

	// Used to pass extra parameters to the provider.
	ExtraParams map[string]string `json:"-"`

	// Skip cost accumulation for this provider when using subscription or flat rate billing.
	FlatRate bool `json:"flat_rate,omitempty" jsonschema:"description=Flat-rate mode for this provider"`

	// AutoDiscoverModels controls model discovery via /v1/models endpoint.
	// When Models is empty and this is nil or true, Phosphor auto-discovers
	// models. When true and Models is non-empty, discovered models are
	// merged in (user-specified models take precedence). When false,
	// only explicitly listed models are used.
	AutoDiscoverModels *bool `json:"discover_models,omitempty" jsonschema:"description=Auto-discover models from /v1/models endpoint. When true with existing models they are merged (yours win),default=true"`

	// DiscoverOverrides lets users set capabilities for auto-discovered
	// models, keyed by model ID. Discovered models have no attachment
	// support by default; enable it here for vision models (e.g. llava).
	// Explicitly listed models under Models are unaffected.
	DiscoverOverrides map[string]DiscoverOverride `json:"discover_overrides,omitempty" jsonschema:"description=Per-model capability overrides applied to auto-discovered models, keyed by model ID"`

	// The provider models
	Models []catwalk.Model `json:"models,omitempty" jsonschema:"description=List of models available from this provider"`
}

// DiscoverOverride holds capability overrides for a single auto-discovered
// model. Only fields that are set (non-nil) are applied; the rest keep the
// discovery default.
type DiscoverOverride struct {
	// SupportsAttachments enables image/file attachments for the model.
	SupportsAttachments *bool `json:"supports_attachments,omitempty" jsonschema:"description=Whether this discovered model supports image attachments"`
}

// ToProvider converts the [ProviderConfig] to a [catwalk.Provider].
func (c *ProviderConfig) ToProvider() catwalk.Provider {
	// Convert config provider to provider.Provider format
	provider := catwalk.Provider{
		Name:   c.Name,
		ID:     catwalk.InferenceProvider(c.ID),
		Models: make([]catwalk.Model, len(c.Models)),
	}

	// Convert models
	for i, model := range c.Models {
		provider.Models[i] = catwalk.Model{
			ID:                     model.ID,
			Name:                   model.Name,
			CostPer1MIn:            model.CostPer1MIn,
			CostPer1MOut:           model.CostPer1MOut,
			CostPer1MInCached:      model.CostPer1MInCached,
			CostPer1MOutCached:     model.CostPer1MOutCached,
			ContextWindow:          model.ContextWindow,
			DefaultMaxTokens:       model.DefaultMaxTokens,
			CanReason:              model.CanReason,
			ReasoningLevels:        model.ReasoningLevels,
			DefaultReasoningEffort: model.DefaultReasoningEffort,
			SupportsImages:         model.SupportsImages,
		}
	}

	return provider
}

func (c *ProviderConfig) SetupGitHubCopilot() {
	maps.Copy(c.ExtraHeaders, copilot.Headers())
}

// grokChatProxyBaseURL is the endpoint that bills against a Grok/X
// subscription. It is distinct from the pay-as-you-go api.x.ai surface,
// which is metered by API spend tier and returns a 0/0 rate limit for
// subscription accounts.
const grokChatProxyBaseURL = "https://cli-chat-proxy.grok.com/v1"

// minGrokClientVersion is the version floor the Grok chat proxy currently
// enforces: requests reporting anything below it are rejected with HTTP 426
// "Upgrade Required". It is used only to validate the locally installed CLI
// version — when the installed CLI is older than this, we report
// defaultGrokClientVersion instead so we never inherit an outdated version.
const minGrokClientVersion = "1.0.13"

// defaultGrokClientVersion is the version reported when no (valid) Grok CLI is
// installed, or when the installed CLI is below the floor. It carries headroom
// above minGrokClientVersion so a modest floor bump doesn't immediately
// re-trigger the gate. It matches the fallback used by the upstream CLI proxy.
const defaultGrokClientVersion = "1.0.46"

// SetupGrokSubscription points the xAI provider at the Grok CLI chat proxy
// and adds the marker headers that route the request against the user's
// subscription entitlement rather than the API-spend meter. It is only
// applied when xAI was authenticated via the OAuth device-code flow.
func (c *ProviderConfig) SetupGrokSubscription() {
	c.BaseURL = grokChatProxyBaseURL
	if c.ExtraHeaders == nil {
		c.ExtraHeaders = make(map[string]string)
	}
	c.ExtraHeaders["x-xai-token-auth"] = "xai-grok-cli"
	c.ExtraHeaders["x-grok-client-identifier"] = "phosphor"
	c.ExtraHeaders["x-grok-client-version"] = grokClientVersion()
}

// grokClientVersion returns the Grok CLI version to report to the chat
// proxy's version gate (x-grok-client-version). It reports the locally
// installed CLI version when it is present and at or above the proxy's floor;
// otherwise it reports defaultGrokClientVersion. Phosphor's own version is
// never used — the proxy gates on the Grok CLI version, not the third-party
// client's, and reporting an outdated CLI version yields HTTP 426.
func grokClientVersion() string {
	// The Grok CLI writes its version to ~/.grok/version.json. Report that
	// value so subscription requests track the user's installed CLI, but only
	// when it clears the floor — an outdated CLI must not drag us under it.
	data, err := os.ReadFile(filepath.Join(home.Dir(), ".grok", "version.json"))
	if err == nil {
		var payload struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &payload) == nil &&
			payload.Version != "" &&
			!versionLessThan(payload.Version, minGrokClientVersion) {
			return payload.Version
		}
	}
	return defaultGrokClientVersion
}

// versionLessThan reports whether a is numerically below b, comparing the
// leading major.minor.patch numbers and ignoring any pre-release or build
// suffixes. A version that cannot be parsed is treated as older than b.
func versionLessThan(a, b string) bool {
	as, ok := parseVersionParts(a)
	if !ok {
		return true
	}
	bs, ok := parseVersionParts(b)
	if !ok {
		return false
	}
	for i := range bs {
		if as[i] != bs[i] {
			return as[i] < bs[i]
		}
	}
	return false
}

// parseVersionParts extracts the numeric major, minor, and patch components
// from a version string, ignoring any leading "v" and any trailing suffix.
func parseVersionParts(v string) ([3]int, bool) {
	var parts [3]int
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	fields := strings.Split(v, ".")
	if len(fields) == 0 {
		return parts, false
	}
	for i := range parts {
		if i >= len(fields) {
			return parts, true
		}
		n, err := strconv.Atoi(fields[i])
		if err != nil {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}

type MCPType string

const (
	MCPStdio MCPType = "stdio"
	MCPSSE   MCPType = "sse"
	MCPHttp  MCPType = "http"
)

type MCPConfig struct {
	Command       string            `json:"command,omitempty" jsonschema:"description=Command to execute for stdio MCP servers,example=npx"`
	Env           map[string]string `json:"env,omitempty" jsonschema:"description=Environment variables to set for the MCP server"`
	Args          []string          `json:"args,omitempty" jsonschema:"description=Arguments to pass to the MCP server command"`
	Type          MCPType           `json:"type" jsonschema:"required,description=Type of MCP connection,enum=stdio,enum=sse,enum=http,default=stdio"`
	URL           string            `json:"url,omitempty" jsonschema:"description=URL for HTTP or SSE MCP servers,format=uri,example=http://localhost:3000/mcp"`
	Disabled      bool              `json:"disabled,omitempty" jsonschema:"description=Whether this MCP server is disabled,default=false"`
	DisabledTools []string          `json:"disabled_tools,omitempty" jsonschema:"description=List of tools from this MCP server to disable,example=get-library-doc"`
	EnabledTools  []string          `json:"enabled_tools,omitempty" jsonschema:"description=Allow list of tools from this MCP server,example=get-library-doc"`
	Timeout       int               `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds for MCP server connections,default=15,example=30,example=60,example=120"`

	// Headers are HTTP headers for HTTP/SSE MCP servers. Values run
	// through shell expansion at MCP startup, so $VAR and $(cmd)
	// work. A header whose value resolves to the empty string (unset
	// bare $VAR under lenient nounset, $(echo), or literal "") is
	// omitted from the outgoing request rather than sent as
	// "Header:".
	Headers map[string]string `json:"headers,omitempty" jsonschema:"description=HTTP headers for HTTP/SSE MCP servers"`
}

type LSPConfig struct {
	Disabled    bool              `json:"disabled,omitempty" jsonschema:"description=Whether this LSP server is disabled,default=false"`
	Command     string            `json:"command,omitempty" jsonschema:"description=Command to execute for the LSP server,example=gopls"`
	Args        []string          `json:"args,omitempty" jsonschema:"description=Arguments to pass to the LSP server command"`
	Env         map[string]string `json:"env,omitempty" jsonschema:"description=Environment variables to set to the LSP server command"`
	FileTypes   []string          `json:"filetypes,omitempty" jsonschema:"description=File types this LSP server handles,example=go,example=mod,example=rs,example=c,example=js,example=ts"`
	RootMarkers []string          `json:"root_markers,omitempty" jsonschema:"description=Files or directories that indicate the project root,example=go.mod,example=package.json,example=Cargo.toml"`
	InitOptions map[string]any    `json:"init_options,omitempty" jsonschema:"description=Initialization options passed to the LSP server during initialize request"`
	Options     map[string]any    `json:"options,omitempty" jsonschema:"description=LSP server-specific settings passed during initialization"`
	Timeout     int               `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds for LSP server initialization,default=30,example=60,example=120"`
}

// TUIOptions defines options for the TUI interface.
// LandingComponentConfig defines a single component on the landing screen.
// Display order is determined by the position in the components array.
// Components are visible by default; set `hidden` to true to hide.
type LandingComponentConfig struct {
	// ID is the unique identifier for the component.
	ID string `json:"id" jsonschema:"required,description=Component ID,enum=recent_sessions,enum=quick_actions,enum=active_project,enum=active_llm,enum=capabilities"`
	// Hidden controls whether the component is hidden from the landing screen.
	// Defaults to false (visible).
	Hidden bool `json:"hidden,omitempty" jsonschema:"description=Whether this component is hidden,default=false"`
	// MaxItems limits the number of items shown (applies to Recent Sessions).
	MaxItems int `json:"max_items,omitempty" jsonschema:"description=Maximum number of items to display (applies to Recent Sessions),minimum=1,default=5"`
}

// LandingConfig defines the layout and components of the startup landing screen.
// Components are displayed in the order they appear in the array.
type LandingConfig struct {
	// MaxColumns is the maximum number of columns to use for the layout.
	MaxColumns int `json:"max_columns,omitempty" jsonschema:"description=Maximum number of columns,default=2"`
	// MinColWidth is the minimum width per column before stacking.
	MinColWidth int `json:"min_col_width,omitempty" jsonschema:"description=Minimum column width before stacking,default=40"`
	// Gap is the horizontal space between columns.
	Gap int `json:"gap,omitempty" jsonschema:"description=Horizontal space between columns,default=4"`
	// VerticalGap is the number of blank lines between components in the same column.
	VerticalGap int `json:"vertical_gap,omitempty" jsonschema:"description=Blank lines between stacked components in a column,default=1"`
	// Components defines the components to show on the landing screen.
	// Components are visible by default; use `hidden` to opt out.
	Components []LandingComponentConfig `json:"components,omitempty" jsonschema:"description=List of components to show on the landing screen"`
}

// DefaultLandingConfig returns the default landing screen configuration.
// Components are displayed in the order they appear in the array.
func DefaultLandingConfig() LandingConfig {
	return LandingConfig{
		MaxColumns:  2,
		MinColWidth: 40,
		Gap:         4,
		VerticalGap: 1,
		Components: []LandingComponentConfig{
			{ID: "recent_sessions", MaxItems: 5},
			{ID: "quick_actions"},
			{ID: "active_project"},
			{ID: "active_llm"},
			{ID: "capabilities"},
		},
	}
}

// SidebarComponentConfig defines a single component in the sidebar.
// Components are visible by default; set `hidden` to true to hide.
type SidebarComponentConfig struct {
	// ID is the unique identifier for the sidebar component.
	ID string `json:"id" jsonschema:"required,description=Component ID,enum=logo,enum=session_title,enum=working_dir,enum=active_llm,enum=goal,enum=workspace_search,enum=files,enum=lsps,enum=mcps,enum=skills,enum=memory"`
	// Hidden controls whether the component is hidden in the sidebar.
	// Defaults to false (visible).
	Hidden bool `json:"hidden,omitempty" jsonschema:"description=Whether this component is hidden,default=false"`
	// MaxItems limits the number of items shown for list-type components (files, lsps, mcps, skills).
	MaxItems int `json:"max_items,omitempty" jsonschema:"description=Maximum items to display for list components,minimum=1,default=10"`
}

// SidebarLayoutConfig defines the layout and components of the right sidebar.
// Components are displayed in the order they appear in the array.
type SidebarLayoutConfig struct {
	// VerticalGap is the number of blank lines between components.
	VerticalGap int `json:"vertical_gap,omitempty" jsonschema:"description=Blank lines between stacked components,default=1"`
	// Components defines the sidebar components.
	// Components are visible by default; use `hidden` to opt out.
	Components []SidebarComponentConfig `json:"components,omitempty" jsonschema:"description=List of sidebar components"`
}

// DefaultSidebarConfig returns the default sidebar layout configuration.
// Components are displayed in the order they appear in the array.
func DefaultSidebarConfig() SidebarLayoutConfig {
	return SidebarLayoutConfig{
		VerticalGap: 1,
		Components: []SidebarComponentConfig{
			{ID: "logo"},
			{ID: "session_title"},
			{ID: "working_dir"},
			{ID: "active_llm"},
			{ID: "goal"},
			{ID: "files"},
			{ID: "lsps"},
			{ID: "mcps"},
			{ID: "skills"},
			{ID: "memory"},
		},
	}
}

// TUIOptions defines options for the TUI interface.
type TUIOptions struct {
	CompactMode bool   `json:"compact_mode,omitempty" jsonschema:"description=Enable compact mode for the TUI interface,default=false"`
	DiffMode    string `json:"diff_mode,omitempty" jsonschema:"description=Diff mode for the TUI interface,enum=unified,enum=split"`
	Theme       string `json:"theme,omitempty" jsonschema:"description=Name of built-in theme, theme file name, or path to a custom JSON/YAML theme file"`

	// ShowThinking controls whether the assistant's reasoning trace is
	// displayed in the chat. It is display-only: the reasoning stays in the
	// stored message and in the model context regardless of this setting.
	// A nil value (the key absent from the config) defaults to hidden.
	ShowThinking *bool `json:"show_thinking,omitempty" jsonschema:"description=Display the agent's thinking output in the chat,default=false"`

	Completions Completions       `json:"completions,omitzero" jsonschema:"description=Completions UI options"`
	Transparent *bool             `json:"transparent,omitempty" jsonschema:"description=Enable transparent background for the TUI interface,default=false"`
	KeyBindings map[string]string `json:"keybindings,omitempty" jsonschema:"description=Custom TUI key bindings. Keys are binding names, values are key combinations (e.g., \"ctrl+alt+v\"). Unspecified bindings use defaults."`

	HistoryLimit     *int `json:"history_limit,omitempty" jsonschema:"description=Initial number of messages to load in chat history,default=100"`
	HistoryBatchSize *int `json:"history_batch_size,omitempty" jsonschema:"description=Number of messages to load when pagination is triggered,default=50"`

	// Landing configures the startup landing screen layout.
	Landing *LandingConfig `json:"landing,omitempty" jsonschema:"description=Configuration for the startup landing screen layout"`

	// Sidebar configures the right sidebar layout.
	Sidebar *SidebarLayoutConfig `json:"sidebar,omitempty" jsonschema:"description=Configuration for the right sidebar layout"`

	// ToolOutput configures how much of each tool's result is displayed.
	ToolOutput *ToolOutput `json:"tool_output,omitempty" jsonschema:"description=Tool result display options"`
}

// ToolOutputMode describes how much of a tool result is displayed.
type ToolOutputMode string

const (
	// ToolOutputCollapsed shows only the tool header, hiding the result body.
	ToolOutputCollapsed ToolOutputMode = "collapsed"
	// ToolOutputShort shows the default capped number of result lines.
	ToolOutputShort ToolOutputMode = "short"
	// ToolOutputFull shows the entire result body.
	ToolOutputFull ToolOutputMode = "full"
)

// DefaultToolOutputMode is the mode used when nothing is configured. It is
// a var rather than a const alias so swaggo does not collect it as an extra
// (duplicate-valued) member of the ToolOutputMode enum.
var DefaultToolOutputMode = ToolOutputCollapsed

// ToolOutputDisplayModes lists the valid modes in display order.
var ToolOutputDisplayModes = []ToolOutputMode{
	ToolOutputCollapsed,
	ToolOutputShort,
	ToolOutputFull,
}

// ParseToolOutputMode parses a mode string; unknown values map to
// [DefaultToolOutputMode] so a malformed config degrades to today's behavior.
func ParseToolOutputMode(s string) ToolOutputMode {
	for _, m := range ToolOutputDisplayModes {
		if string(m) == s {
			return m
		}
	}
	return DefaultToolOutputMode
}

// ToolOutput configures how tool result bodies are displayed in the chat.
// It is display-only: tool results stay in the stored messages and in the
// model context regardless of this setting.
type ToolOutput struct {
	// Default applies to every tool without a per-tool override.
	Default ToolOutputMode `json:"default,omitempty" jsonschema:"description=Display mode for tools without a per-tool override,enum=collapsed,enum=short,enum=full,default=collapsed"`
	// PerTool overrides the default for specific tool names (e.g. "bash").
	// An empty override value falls back to Default.
	PerTool map[string]ToolOutputMode `json:"per_tool,omitempty" jsonschema:"description=Per-tool display mode overrides keyed by tool name"`
	// Limit is the number of result lines shown in short mode. Unset uses
	// the UI default. It does not affect full mode or user-expanded output.
	Limit *int `json:"limit,omitempty" jsonschema:"description=Line cap for short-mode tool output,default=10"`
}

// ModeFor returns the display mode for the given tool, falling back to the
// default (collapsed) for unset values.
func (t *ToolOutput) ModeFor(tool string) ToolOutputMode {
	if t == nil {
		return DefaultToolOutputMode
	}
	mode := DefaultToolOutputMode
	if t.Default != "" {
		mode = ParseToolOutputMode(string(t.Default))
	}
	if ov, ok := t.PerTool[tool]; ok && ov != "" {
		mode = ParseToolOutputMode(string(ov))
	}
	return mode
}

// LineLimit returns the configured short-mode line cap, or 0 when unset
// (unset means the UI default applies).
func (t *ToolOutput) LineLimit() int {
	if t == nil || t.Limit == nil || *t.Limit <= 0 {
		return 0
	}
	return *t.Limit
}

// HistoryLimits returns the user-defined history_limit and history_batch_size, or their defaults.
func (t *TUIOptions) HistoryLimits() (limit, batchSize int) {
	if t == nil {
		return 100, 50
	}
	return ptrValOr(t.HistoryLimit, 100), ptrValOr(t.HistoryBatchSize, 50)
}

// ThinkingVisible reports whether the thinking output should be displayed in
// the chat. The default is false, which covers both a nil *TUIOptions and a
// missing show_thinking key, so thinking stays hidden unless the user opted
// in. Hiding it affects rendering only; the reasoning remains part of the
// stored message and of the model context.
func (t *TUIOptions) ThinkingVisible() bool {
	if t == nil {
		return false
	}
	return ptrValOr(t.ShowThinking, false)
}

// Completions defines options for the completions UI.
type Completions struct {
	MaxDepth *int `json:"max_depth,omitempty" jsonschema:"description=Maximum depth for the ls tool,default=0,example=10"`
	MaxItems *int `json:"max_items,omitempty" jsonschema:"description=Maximum number of items to return for the ls tool,default=1000,example=100"`
}

func (c Completions) Limits() (depth, items int) {
	return ptrValOr(c.MaxDepth, 0), ptrValOr(c.MaxItems, 0)
}

type Permissions struct {
	AllowedTools  []string `json:"allowed_tools,omitempty" jsonschema:"description=List of tools that don't require permission prompts,example=bash,example=view"`
	AllowCommands []string `json:"allow_commands,omitempty" jsonschema:"description=Shell command prefixes that don't require permission prompts, matched against every program in the parsed command,example=git,example=go build,example=gh pr"`
}

type TrailerStyle string

const (
	TrailerStyleNone         TrailerStyle = "none"
	TrailerStyleCoAuthoredBy TrailerStyle = "co-authored-by"
	TrailerStyleAssistedBy   TrailerStyle = "assisted-by"
)

type Attribution struct {
	TrailerStyle  TrailerStyle `json:"trailer_style,omitempty" jsonschema:"description=Style of attribution trailer to add to commits,enum=none,enum=co-authored-by,enum=assisted-by,default=assisted-by"`
	CoAuthoredBy  *bool        `json:"co_authored_by,omitempty" jsonschema:"description=Deprecated: use trailer_style instead"`
	GeneratedWith bool         `json:"generated_with,omitempty" jsonschema:"description=Add Generated with Phosphor line to commit messages and issues and PRs,default=true"`
}

// JSONSchemaExtend marks the co_authored_by field as deprecated in the schema.
func (Attribution) JSONSchemaExtend(schema *jsonschema.Schema) {
	if schema.Properties != nil {
		if prop, ok := schema.Properties.Get("co_authored_by"); ok {
			prop.Deprecated = true
		}
	}
}

type Options struct {
	ContextPaths                       []string    `json:"context_paths,omitempty" jsonschema:"description=Paths to files containing context information for the AI,example=.cursorrules,example=PHOSPHOR.md"`
	GlobalContextPaths                 []string    `json:"global_context_paths,omitempty" jsonschema:"description=Paths to files containing global context information for the AI,default=~/.config/phosphor/PHOSPHOR.md,default=~/.config/AGENTS.md"`
	SkillsPaths                        []string    `json:"skills_paths,omitempty" jsonschema:"description=Paths to directories containing Agent Skills (folders with SKILL.md files),example=~/.config/phosphor/skills,example=./skills"`
	TUI                                *TUIOptions `json:"tui,omitempty" jsonschema:"description=Terminal user interface options"`
	Debug                              bool        `json:"debug,omitempty" jsonschema:"description=Enable debug logging,default=false"`
	DebugLSP                           bool        `json:"debug_lsp,omitempty" jsonschema:"description=Enable debug logging for LSP servers,default=false"`
	DisableAutoSummarize               bool        `json:"disable_auto_summarize,omitempty" jsonschema:"description=Disable automatic conversation summarization,default=false"`
	AutoContinueAfterSummary           bool        `json:"auto_continue_after_summary,omitempty" jsonschema:"description=After auto-summarization always queue a continuation turn so the agent resumes without user input. Automatically enabled for NonInteractive sessions (cron and headless). Default=false (conservative: only continues when the turn was clearly cut off mid-task).,default=false"`
	SummarizeThreshold                 float64     `json:"summarize_threshold,omitempty" jsonschema:"description=Fraction of context window at which to trigger auto-summarization (0-1, default=0.8),default=0.8"`
	SummarizeModel                     string      `json:"summarize_model,omitempty" jsonschema:"description=Summarization model, one of main, large (default), or small,enum=main,enum=large,enum=small,default=main"`
	SummarizeToolOutputChars           int         `json:"summarize_tool_output_chars,omitempty" jsonschema:"description=Max chars to keep per tool output during compaction pruning,default=200"`
	SummarizeToolOutputAggressiveChars int         `json:"summarize_tool_output_aggressive_chars,omitempty" jsonschema:"description=Max chars per tool output for overflow recovery pruning,default=50"`
	// DataDirectory is where Phosphor keeps per-project state such as
	// the SQLite database and workspace overrides. Relative paths are
	// resolved against the working directory; absolute paths are used
	// verbatim. After defaulting the stored value is always absolute.
	DataDirectory             string       `json:"data_directory,omitempty" jsonschema:"description=Directory for storing application data. Relative paths are resolved against the working directory; absolute paths are used as-is.,default=.phosphor,example=.phosphor"`
	DisabledTools             []string     `json:"disabled_tools,omitempty" jsonschema:"description=List of built-in tools to disable and hide from the agent,example=bash,example=sourcegraph"`
	DisableProviderAutoUpdate bool         `json:"disable_provider_auto_update,omitempty" jsonschema:"description=Disable providers auto-update,default=false"`
	DisableDefaultProviders   bool         `json:"disable_default_providers,omitempty" jsonschema:"description=Ignore all default/embedded providers. When enabled\\, providers must be fully specified in the config file with base_url\\, models\\, and api_key - no merging with defaults occurs,default=false"`
	Attribution               *Attribution `json:"attribution,omitempty" jsonschema:"description=Attribution settings for generated content"`
	InitializeAs              string       `json:"initialize_as,omitempty" jsonschema:"description=Name of the context file to create/update during project initialization,default=AGENTS.md,example=AGENTS.md,example=PHOSPHOR.md,example=CLAUDE.md,example=docs/LLMs.md"`
	AutoLSP                   *bool        `json:"auto_lsp,omitempty" jsonschema:"description=Automatically setup LSPs based on root markers,default=true"`
	Progress                  *bool        `json:"progress,omitempty" jsonschema:"description=Show indeterminate progress updates during long operations,default=true"`
	DisableNotifications      bool         `json:"disable_notifications,omitempty" jsonschema:"description=Deprecated: Use notification_style instead. Disable desktop notifications,default=false"`
	NotificationStyle         string       `json:"notification_style,omitempty" jsonschema:"description=Notification style to use. Options: auto (default), native, osc, bell, disabled. Auto selects based on environment: native for local sessions, osc for SSH (with automatic OSC 99/777 detection).,enum=auto,enum=native,enum=osc,enum=bell,enum=disabled,default=auto"`
	DisabledSkills            []string     `json:"disabled_skills,omitempty" jsonschema:"description=List of skill names to disable and hide from the agent,example=phosphor-config"`

	// Logging controls application-wide logging behavior. When nil,
	// logging is disabled by default (safe by default). Users must
	// explicitly opt-in to enable logging and configure its behavior.
	Logging *LoggingOptions `json:"logging,omitempty" jsonschema:"description=Logging configuration. When omitted, logging is disabled."`

	// Agent holds agent-specific runtime configuration such as reflection
	// and turn limits. When nil, sensible defaults are applied at use time.
	Agent *AgentConfig `json:"agent,omitempty" jsonschema:"description=Agent runtime configuration"`
}

// AgentConfig controls agent-specific runtime behavior.
type AgentConfig struct {
	// ActiveProfile is the name of the active prompt/governance profile to load.
	ActiveProfile string `json:"active_profile,omitempty" jsonschema:"description=Active prompt profile (e.g. fiduciary, standard, experimental),default=default"`

	// EnableReflection toggles self-critique reflection after each LLM
	// response. When true, the agent reviews its output against the
	// critical_rules and performs a mandatory self-correction pass before
	// yielding the final answer.
	EnableReflection bool `json:"enable_reflection,omitempty" jsonschema:"description=Enable self-critique reflection after each LLM response,default=false"`

	// MaxTurns caps the number of tool-use turns per prompt. A value of 0
	// means no limit. This prevents runaway agent loops on complex tasks.
	MaxTurns int `json:"max_turns,omitempty" jsonschema:"description=Maximum number of tool-use turns per prompt (0 = unlimited),default=0"`

	// MaxTokensContinuations caps the number of automatic continuation turns
	// the agent may start after a step ends with FinishReasonMaxTokens - the
	// model ran out of its output/thinking token budget mid-generation
	// rather than choosing to end its turn. Each continuation costs a full
	// model round trip, so this is a separate, independently tunable budget
	// from the unrelated forced-stop continuation (see pkg/agent/runid.go),
	// which recovers from a different condition (a raw ChatML control token
	// forcing generation to stop). A value of 0 means use the built-in
	// default (2); a negative value disables the budget entirely (unlimited
	// continuations).
	MaxTokensContinuations int `json:"max_tokens_continuations,omitempty" jsonschema:"description=Maximum automatic continuations after a step hits its token/thinking budget mid-generation (0 = default 2\\, negative = unlimited),default=0"`

	// MaxContinuations caps the number of synthetic continuation turns the
	// goal runtime may start for a single active goal before the goal is
	// auto-paused and the user is asked to review progress and resume. A
	// value of 0 means use the built-in default (25); a negative value
	// disables the budget entirely (unlimited). This is the guardrail that
	// stops a goal that never calls update_goal from burning tokens forever.
	MaxContinuations int `json:"max_continuations,omitempty" jsonschema:"description=Maximum number of goal continuation turns before the goal is auto-paused for review (0 = default 25, negative = unlimited),default=0"`

	// GoalWatchdogIntervalSeconds is the delay between goal watchdog
	// sweeps. The watchdog periodically finds sessions that still hold an
	// active goal but are running nothing (process restarted, a
	// continuation goroutine died, an error left the session idle) and
	// re-arms them. A value of 0 means use the built-in default (30
	// seconds).
	GoalWatchdogIntervalSeconds int `json:"goal_watchdog_interval_seconds,omitempty" jsonschema:"description=Seconds between goal watchdog sweeps that revive idle active goals (0 = default 30),default=0"`

	// DisableGoalWatchdog turns the watchdog off entirely, restoring the
	// old purely edge-triggered goal behavior where a stalled session
	// waits for a manual /goal resume.
	DisableGoalWatchdog bool `json:"disable_goal_watchdog,omitempty" jsonschema:"description=Disable the goal watchdog that revives idle active goals,default=false"`

	// MaxConsecutiveErrors is how many continuation turns in a row a goal
	// may fail before the goal runtime auto-pauses it and asks for
	// review. Transient failures (rate limits, 5xx, network errors) are
	// retried with exponential backoff up to this limit; permanent
	// failures pause immediately. A value of 0 means use the built-in
	// default (5); a negative value disables the cap (retry transient
	// errors indefinitely, still bounded by max_continuations).
	MaxConsecutiveErrors int `json:"max_consecutive_errors,omitempty" jsonschema:"description=Consecutive failed goal continuation turns tolerated before auto-pause (0 = default 5, negative = unlimited),default=0"`

	// MaxConsecutiveToolFailures is how many consecutive failures of the
	// same tool the loop guard tolerates before stopping the run. A value
	// of 0 means use the built-in default (2); a negative value disables
	// the guard (tool failures never halt the run). Interactive sessions
	// can keep the tight default because a human can steer; headless runs
	// use MaxConsecutiveToolFailuresHeadless instead.
	MaxConsecutiveToolFailures int `json:"max_consecutive_tool_failures,omitempty" jsonschema:"description=Consecutive same-tool failures the loop guard tolerates before halting (0 = default 2\\, negative = unlimited),default=0"`

	// MaxConsecutiveToolFailuresHeadless is the same budget for headless
	// and unattended runs (`phosphor run`, scheduled jobs): iterative
	// debugging (build, test, edit, retry) legitimately fails several
	// times in a row with no human to steer. A value of 0 means use the
	// built-in default (8); a negative value disables the guard.
	MaxConsecutiveToolFailuresHeadless int `json:"max_consecutive_tool_failures_headless,omitempty" jsonschema:"description=Consecutive same-tool failures tolerated in headless/unattended runs (0 = default 8\\, negative = unlimited),default=0"`

	// BashTimeoutSec is the default per-command wall-clock timeout for the
	// bash tool, in seconds. A value of 0 means use the built-in default
	// (300); a negative value disables the timeout entirely, so a command
	// (for example a hung test suite or a build waiting on the network)
	// may run indefinitely. A positive value caps every bash command at
	// that many seconds unless the call overrides it with its own timeout.
	BashTimeoutSec int `json:"bash_timeout_sec,omitempty" jsonschema:"description=Default per-command bash timeout in seconds (0 = default 300\\, negative = disabled),default=0"`

	// StructuralSearchLanguages restricts which languages appear in the
	// structural_search tool description in the system prompt. When empty,
	// all supported languages are listed. Setting a non-empty list causes
	// only those languages (by canonical name) to be shown, saving tokens
	// for projects that work with a limited set of languages.
	StructuralSearchLanguages []string `json:"structural_search_languages,omitempty" jsonschema:"description=Restrict structural_search tool description to specific languages (empty = all supported languages). Valid values: go, cpp, c, bash, hcl, json, html, css, toml, scala, typescript, javascript, python, php, sql, rust, csharp"`

	// MicroCompaction elides stale tool outputs from the cold zone of the
	// transcript before they are sent to the model. When nil, the pass is
	// disabled.
	MicroCompaction *MicroCompactionConfig `json:"microcompaction,omitempty" jsonschema:"description=Deterministic tool-output microcompaction settings"`

	// ToolSearch defers MCP tool schemas out of the advertised tool list and
	// discovers them on demand through the tool_search tool. When nil, MCP
	// tools are advertised directly as before.
	ToolSearch *ToolSearchConfig `json:"tool_search,omitempty" jsonschema:"description=Deferred MCP tool schemas with on-demand tool_search discovery"`
}

// DefaultBashTimeoutSec is the built-in per-command bash timeout (in seconds)
// applied when options.agent.bash_timeout_sec is unset (0).
const DefaultBashTimeoutSec = 300

// EffectiveBashTimeout resolves the per-command bash wall-clock timeout from
// the loaded config. An unset value (0) falls back to the built-in default
// (300s); a negative value disables the timeout (returns 0, so a command may
// run indefinitely); a positive value is used as-is. It is nil-safe at every
// level (Config, Options, Agent).
func EffectiveBashTimeout(cfg *Config) time.Duration {
	sec := 0
	if cfg != nil && cfg.Options != nil && cfg.Options.Agent != nil {
		sec = cfg.Options.Agent.BashTimeoutSec
	}
	switch {
	case sec == 0:
		return DefaultBashTimeoutSec * time.Second
	case sec < 0:
		return 0
	default:
		return time.Duration(sec) * time.Second
	}
}

// ToolSearchConfig controls the deferred-tool-schema feature (G10). MCP tool
// schemas stay out of the prompt until the model discovers them via the
// tool_search tool, keeping the fixed prompt cost flat regardless of how many
// MCP servers are connected. Deferral is purely client-side: MCP servers
// advertise their tools normally and never need to support tool_search.
type ToolSearchConfig struct {
	// Enabled toggles schema deferral for MCP tools. Default: false.
	Enabled bool `json:"enabled,omitempty" jsonschema:"description=Defer MCP tool schemas behind the tool_search tool,default=false"`

	// KeepLoaded lists tool names (mcp_<server>_<tool>) or MCP server names
	// whose schemas stay advertised directly, bypassing discovery. Mirrors
	// the pinned-tool behavior other harnesses express via
	// _meta["anthropic/alwaysLoad"].
	KeepLoaded []string `json:"keep_loaded,omitempty" jsonschema:"description=Tool names or MCP server names whose schemas stay loaded without tool_search,example=mcp_sentry_get_issue,example=sentry"`
}

// MicroCompactionConfig controls the deterministic tool-output elision pass
// (G5). It never involves the LLM: old, redundant tool results are replaced
// with short markers in the outbound prompt only, so the stored transcript
// stays intact and the hot zone of the conversation is never touched.
type MicroCompactionConfig struct {
	// Enabled toggles the microcompaction pass. Default: true (shipped on).
	// An unset value is on; set it to false to opt out.
	Enabled *bool `json:"enabled,omitempty" jsonschema:"description=Enable deterministic tool-output microcompaction,default=true"`

	// Threshold is the fraction of the context window at which elision
	// starts. Elision stays off until usage crosses this fraction, so short
	// sessions never pay any rewriting. Values outside (0, 1] fall back to
	// the built-in default (0.5).
	Threshold float64 `json:"threshold,omitempty" jsonschema:"description=Fraction of the context window at which tool-output elision starts (0-1),default=0.5"`

	// RetentionTurns is the number of most recent conversation turns kept
	// untouched as the hot zone. Only tool outputs older than the hot zone
	// are ever elided. A value of 0 means use the built-in default (8).
	RetentionTurns int `json:"retention_turns,omitempty" jsonschema:"description=Number of most recent turns whose tool outputs are never elided,default=8"`
}

// EnabledOrDefault reports whether the microcompaction pass should run. An
// unset Enabled is on (the feature ships enabled); only an explicit false
// turns it off.
func (m *MicroCompactionConfig) EnabledOrDefault() bool {
	if m == nil || m.Enabled == nil {
		return true
	}
	return *m.Enabled
}

// LoggingOptions configures application logging behavior. All fields are
// optional; defaults are applied in setDefaults if Logging is non-nil but
// any field is zero-valued.
type LoggingOptions struct {
	// Enabled controls whether logging is active. Default: false (safe).
	Enabled bool `json:"enabled,omitempty" jsonschema:"description=Enable application logging,default=false"`

	// Level sets the slog log level. Options: "off", "info", "debug".
	// Default: "info".
	Level string `json:"level,omitempty" jsonschema:"description=Slog log level,enum=off,enum=info,enum=debug,default=info"`

	// MaxSizeMB is the maximum size of a single log file in megabytes
	// before rotation. Default: 10.
	MaxSizeMB int `json:"max_size_mb,omitempty" jsonschema:"description=Maximum log file size in MB before rotation,default=10,maximum=1000"`

	// MaxAgeDays is the maximum number of days to retain old log files.
	// Default: 30.
	MaxAgeDays int `json:"max_age_days,omitempty" jsonschema:"description=Maximum age of log files in days,default=30"`

	// MaxBackups is the maximum number of old log files to retain.
	// Default: 0, which lumberjack treats as "keep all old files";
	// they are only pruned once older than MaxAgeDays. Set a small
	// number (e.g. 5) to bound disk usage regardless of age.
	MaxBackups int `json:"max_backups,omitempty" jsonschema:"description=Maximum number of old log files to retain; 0 keeps all until MaxAgeDays expires,default=0"`

	// Compress enables gzip compression of rotated log files.
	// Default: false.
	Compress bool `json:"compress,omitempty" jsonschema:"description=Enable gzip compression of rotated log files,default=false"`

	// Filters are regex patterns applied to log entries. Entries matching
	// any filter pattern are excluded from the log output. Each filter is
	// a JSON object with "field" and "pattern" keys, e.g.:
	// [{"field": "msg", "pattern": ".*password.*"}].
	Filters []LogFilter `json:"filters,omitempty" jsonschema:"description=Regex filters to exclude matching log entries. Each filter has field and pattern keys."`

	// SourceLevels sets a minimum log level per third-party package
	// path prefix, e.g. {"github.com/charmbracelet/x/powernap/pkg/transport":
	// "info"} keeps LSP transport chatter out of debug logs. These are
	// merged over the built-in defaults, so an entry can also
	// re-enable a source that is gated by default.
	SourceLevels map[string]string `json:"source_levels,omitempty" jsonschema:"description=Minimum log level per source package prefix, merged over built-in defaults"`
}

// LogFilter defines a regex-based exclusion rule for log entries.
type LogFilter struct {
	// Field is the JSON key in the log entry to match against (e.g.,
	// "msg", "source", or any custom key).
	Field string `json:"field" jsonschema:"description=Log entry field to match against,example=msg,example=source"`

	// Pattern is a regular expression applied to the field value. Entries
	// where the field matches this pattern are excluded from logging.
	Pattern string `json:"pattern" jsonschema:"description=Regular expression pattern to exclude matching entries,example=.*password.*,example=.*secret.*"`
}

// ToLogConfig converts LoggingOptions to log.LogConfig for use with
// phosphorlog.Setup. Returns nil if Logging is nil (logging disabled).
func (o *LoggingOptions) ToLogConfig() *log.LogConfig {
	if o == nil || !o.Enabled {
		return nil
	}
	lc := &log.LogConfig{
		Enabled:      true,
		Level:        o.Level,
		MaxSizeMB:    o.MaxSizeMB,
		MaxAgeDays:   o.MaxAgeDays,
		MaxBackups:   o.MaxBackups,
		Compress:     o.Compress,
		SourceLevels: o.SourceLevels,
	}
	for _, f := range o.Filters {
		lc.Filters = append(lc.Filters, log.LogFilter{Field: f.Field, Pattern: f.Pattern})
	}
	return lc
}

type MCPs map[string]MCPConfig

type MCP struct {
	Name string    `json:"name"`
	MCP  MCPConfig `json:"mcp"`
}

func (m MCPs) Sorted() []MCP {
	sorted := make([]MCP, 0, len(m))
	for k, v := range m {
		sorted = append(sorted, MCP{
			Name: k,
			MCP:  v,
		})
	}
	slices.SortFunc(sorted, func(a, b MCP) int {
		return strings.Compare(a.Name, b.Name)
	})
	return sorted
}

type LSPs map[string]LSPConfig

type LSP struct {
	Name string    `json:"name"`
	LSP  LSPConfig `json:"lsp"`
}

func (l LSPs) Sorted() []LSP {
	sorted := make([]LSP, 0, len(l))
	for k, v := range l {
		sorted = append(sorted, LSP{
			Name: k,
			LSP:  v,
		})
	}
	slices.SortFunc(sorted, func(a, b LSP) int {
		return strings.Compare(a.Name, b.Name)
	})
	return sorted
}

// ResolvedEnv returns m.Env with every value expanded through the
// given resolver. The returned slice is of the form "KEY=value" sorted
// by key so callers get deterministic output; the receiver's Env map is
// not mutated. On the first resolution failure it returns nil and an
// error that identifies the offending key; the inner resolver error is
// already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work. Callers are expected to surface it
// (for MCP, via StateError on the status card) rather than silently
// spawn the server with an empty credential.
//
// The resolver choice matters: in server mode pass the shell resolver
// so $VAR / $(cmd) expand; in client mode pass IdentityResolver so the
// template is forwarded verbatim and expansion happens on the server.
func (m MCPConfig) ResolvedEnv(r VariableResolver) ([]string, error) {
	return resolveEnvs(m.Env, r)
}

// ResolvedArgs returns m.Args with every element expanded through the
// given resolver. A fresh slice is allocated; m.Args is never mutated.
// On the first resolution failure it returns nil and an error
// identifying the offending positional index; the inner resolver error
// is already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work.
//
// See ResolvedEnv for guidance on picking a resolver.
func (m MCPConfig) ResolvedArgs(r VariableResolver) ([]string, error) {
	if len(m.Args) == 0 {
		return nil, nil
	}
	out := make([]string, len(m.Args))
	for i, a := range m.Args {
		v, err := r.ResolveValue(a)
		if err != nil {
			return nil, fmt.Errorf("arg %d: %w", i, err)
		}
		out[i] = v
	}
	return out, nil
}

// ResolvedURL returns m.URL expanded through the given resolver. The
// receiver is not mutated. Errors from the resolver are already
// sanitized by ResolveValue and are wrapped with %w for errors.Is/As.
//
// URLs run through the same shell-expansion pipeline as the other
// fields, so a literal '$' (e.g. OData query strings containing
// $filter/$select) must be escaped as '\$' or '${DOLLAR:-$}' to avoid
// being interpreted as a variable reference. Same constraint already
// applies to command, args, env, and headers.
//
// See ResolvedEnv for guidance on picking a resolver.
func (m MCPConfig) ResolvedURL(r VariableResolver) (string, error) {
	if m.URL == "" {
		return "", nil
	}
	v, err := r.ResolveValue(m.URL)
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	return v, nil
}

// ResolvedHeaders returns m.Headers with every value expanded through
// the given resolver. A fresh map is allocated; m.Headers is never
// mutated. On the first resolution failure it returns nil and an error
// identifying the offending header name; the inner resolver error is
// already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work.
//
// A header whose value resolves to the empty string (unset bare $VAR
// under lenient nounset, $(echo), or literal "") is omitted from the
// returned map — sending "X-Auth:" with an empty value is rejected by
// some providers and the user's intent in "optional, env-gated
// header" is clearly "absent when the var isn't set."
//
// See ResolvedEnv for guidance on picking a resolver.
func (m MCPConfig) ResolvedHeaders(r VariableResolver) (map[string]string, error) {
	if len(m.Headers) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(m.Headers))
	// Sort keys so failures are reported deterministically when more
	// than one header would fail.
	keys := make([]string, 0, len(m.Headers))
	for k := range m.Headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v, err := r.ResolveValue(m.Headers[k])
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", k, err)
		}
		if v == "" {
			continue
		}
		registerCredentialValue(k, v)
		out[k] = v
	}
	return out, nil
}

// ResolvedArgs returns l.Args with every element expanded through the
// given resolver. A fresh slice is allocated; l.Args is never mutated.
// On the first resolution failure it returns nil and an error
// identifying the offending positional index; the inner resolver error
// is already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work.
//
// Empty resolved values are kept (a deliberate "empty positional arg"
// like --flag "" is sometimes valid), matching MCPConfig.ResolvedArgs.
//
// The resolver choice matters: in server mode pass the shell resolver
// so $VAR / $(cmd) expand; in client mode pass IdentityResolver so the
// template is forwarded verbatim.
func (l LSPConfig) ResolvedArgs(r VariableResolver) ([]string, error) {
	if len(l.Args) == 0 {
		return nil, nil
	}
	out := make([]string, len(l.Args))
	for i, a := range l.Args {
		v, err := r.ResolveValue(a)
		if err != nil {
			return nil, fmt.Errorf("arg %d: %w", i, err)
		}
		out[i] = v
	}
	return out, nil
}

// ResolvedEnv returns l.Env with every value expanded through the
// given resolver. A fresh map is allocated; l.Env is never mutated.
// On the first resolution failure it returns nil and an error that
// identifies the offending key; the inner resolver error is already
// sanitized by ResolveValue and is wrapped with %w so errors.Is/As
// continues to work.
//
// Empty resolved values are kept ("FOO=" is a legitimate request;
// opt out via ${VAR:+...}), matching MCPConfig.ResolvedEnv.
//
// Shape note: this returns map[string]string rather than the []string
// shape MCPConfig.ResolvedEnv uses because the consumer
// (powernap.ClientConfig.Environment in internal/lsp/client.go) takes
// a map directly — returning a []string here would only force a
// round-trip back to a map at the call site.
//
// See ResolvedArgs for guidance on picking a resolver.
func (l LSPConfig) ResolvedEnv(r VariableResolver) (map[string]string, error) {
	if len(l.Env) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(l.Env))
	// Sort keys so failures are reported deterministically when more
	// than one value would fail.
	keys := make([]string, 0, len(l.Env))
	for k := range l.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v, err := r.ResolveValue(l.Env[k])
		if err != nil {
			return nil, fmt.Errorf("env %q: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

type Agent struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// This is the id of the system prompt used by the agent
	Disabled bool `json:"disabled,omitempty"`

	Model SelectedModelType `json:"model" jsonschema:"required,description=The model type to use for this agent,enum=large,enum=small,default=large"`

	// The available tools for the agent
	//  if this is nil, all tools are available
	AllowedTools []string `json:"allowed_tools,omitempty"`

	// this tells us which MCPs are available for this agent
	//  if this is empty all mcps are available
	//  the string array is the list of tools from the AllowedMCP the agent has available
	//  if the string array is nil, all tools from the AllowedMCP are available
	AllowedMCP map[string][]string `json:"allowed_mcp,omitempty"`

	// Overrides the context paths for this agent
	ContextPaths []string `json:"context_paths,omitempty"`
}

type Tools struct {
	Ls   ToolLs   `json:"ls,omitzero"`
	Grep ToolGrep `json:"grep,omitzero"`
	Bash ToolBash `json:"bash,omitzero"`
	Gh   ToolGh   `json:"gh,omitzero"`
	Git  ToolGit  `json:"git,omitzero"`
	// WebFetch configures the web_fetch and web_search tools.
	WebFetch ToolWebFetch `json:"web_fetch,omitzero"`
}

// Git push policy values for tools.git.push_policy.
const (
	// GitPushPolicyPrompt requires interactive approval for every push
	// and fails closed in headless runs (the default).
	GitPushPolicyPrompt = "prompt"
	// GitPushPolicyFeatureBranches lets unattended (YOLO and headless)
	// runs push non-default branches without a prompt. Default-branch
	// pushes, workflow-touching pushes, force pushes, and secret-gate
	// hits remain gated or blocked regardless.
	GitPushPolicyFeatureBranches = "feature_branches"
)

// ToolGit holds configuration for the mediated git tool's approval
// posture.
type ToolGit struct {
	// PushPolicy selects how git push is approved. "prompt" (default)
	// requires interactive approval for every push and fails closed in
	// headless runs. "feature_branches" additionally allows unattended
	// pushes to non-default branches; default-branch pushes and
	// workflow-touching pushes stay gated. Workspace files may not widen
	// this past the operator's configured value.
	PushPolicy string `json:"push_policy,omitempty" jsonschema:"description=Approval posture for git push: 'prompt' (default\\, always interactive) or 'feature_branches' (unattended pushes to non-default branches allowed).,enum=prompt,enum=feature_branches"`

	// AllowMultipleRepos, when true (the default), lets the git and gh
	// tools target git repositories that live in child directories of
	// the workspace via the optional `repo` parameter. When false, the
	// tools operate only on the repository at the workspace root. Each
	// targeted repo still requires its own origin approval before any
	// remote operation (push/pull/fetch); discovery never grants trust.
	AllowMultipleRepos *bool `json:"allow_multiple_repos,omitempty" jsonschema:"description=Allow the git/gh tools to target git repositories in child directories via the repo parameter. Each repo still needs per-repo origin approval for remote ops. Default true; set false to restrict to the workspace root only.,default=true"`
}

// GitPushPolicy returns the effective push policy, defaulting to
// "prompt" when unset or unrecognized.
func (t ToolGit) GitPushPolicy() string {
	switch t.PushPolicy {
	case GitPushPolicyFeatureBranches:
		return GitPushPolicyFeatureBranches
	default:
		return GitPushPolicyPrompt
	}
}

// MultipleReposAllowed reports whether targeting git repositories in
// child directories is enabled. Defaults to true when unset so common
// parent-directory workspaces work without configuration.
func (t ToolGit) MultipleReposAllowed() bool {
	return t.AllowMultipleRepos == nil || *t.AllowMultipleRepos
}

// ToolGh holds configuration for the mediated gh tool's credential
// posture.
type ToolGh struct {
	// TokenEnv names an environment variable holding a repo-scoped
	// fine-grained personal access token. The value itself may use the
	// same variable forms as provider api_key values — NAME, $NAME,
	// ${NAME} — and is resolved at config load; the resolution
	// produces the variable *name*, whose value is then read fresh on
	// every gh invocation. Command substitution $(cmd) is rejected:
	// workspace-supplied config must never execute a shell command
	// before the workspace is trusted. When set and the variable is
	// populated, its value is injected as GH_TOKEN into the host-side
	// gh subprocess and GITHUB_TOKEN is stripped from that subprocess,
	// so the override unambiguously selects the credential. The token
	// value itself lives in the environment, never in the config file,
	// and is never logged or returned to the model. When unset, empty,
	// or unresolved, gh falls back to host authentication (gh auth
	// login), so operators should verify the resolved variable name and
	// that its token is nonempty before relying on the restriction.
	TokenEnv string `json:"token_env,omitempty" jsonschema:"description=Environment variable holding a repo-scoped fine-grained PAT injected as GH_TOKEN into host-side gh calls. Accepts NAME\\, $NAME\\, or ${NAME}; command substitution is rejected and the resolved value is the variable name."`
}

// ToolWebFetch holds configuration for the web_fetch and web_search tools.
type ToolWebFetch struct {
	// IPAllowList is a list of IP addresses or CIDR ranges that are allowed
	// to be reached by the web_fetch and web_search tools. When set, the
	// tools will bypass the IP-block policy for these destinations.
	// Example: "192.168.0.0/24", "10.0.0.0/8", "127.0.0.1"
	IPAllowList []string `json:"ip_allow_list,omitempty" jsonschema:"description=Allowlist of IP addresses or CIDR ranges that the web tools may reach. Overrides the default IP-block policy."`

	// AllowRawIPs, when true, allows the web_fetch and web_search tools to
	// reach raw IP addresses (e.g. 192.168.1.1) without FQDN. When false
	// (the default), only FQDN destinations are allowed.
	AllowRawIPs bool `json:"allow_raw_ips,omitempty" jsonschema:"description=Allow the web tools to reach raw IP addresses. Default false (FQDN required)."`
}

// ToolBash holds configuration for the bash tool's security posture.
type ToolBash struct {
	// AllowedEnv is an allowlist of environment variable names the agent's
	// shell may see. When nil or empty, a safe default is used (PATH, HOME,
	// TERM, etc.) that covers typical development needs while excluding
	// secrets and sensitive host state. Matching is case-insensitive on
	// Windows where the environment is case-insensitive.
	AllowedEnv []string `json:"allowed_env,omitempty" jsonschema:"description=Allowlist of environment variable names the bash tool may see. When empty, a safe default is used."`

	// BannedCommands is a list of additional command names to block beyond
	// the built-in defaults. Entries are matched against argv[0] (the
	// command name). Supports cross-platform entries such as "set" for
	// Windows or "launchctl" for macOS.
	BannedCommands []string `json:"banned_commands,omitempty" jsonschema:"description=Additional command names to block beyond the built-in defaults."`

	// AllowInlineExecution, when true, permits interpreters and shells to
	// be invoked with inline code execution flags (-c, -e, -r). When false
	// (the default), commands like `python -c`, `node -e`, `perl -e`,
	// `bash -c`, etc. are blocked because they bypass shell-level security
	// controls by executing arbitrary code in another runtime. Normal script
	// invocation (python script.py, node build.js) is unaffected.
	AllowInlineExecution bool `json:"allow_inline_execution,omitempty" jsonschema:"description=Allow interpreters and shells to be invoked with inline code execution flags (-c, -e, -r). Default false (blocked)."`

	// TrustedExtraRoots are additional absolute directories that the bash
	// tool may access alongside the workspace. The OS temporary directory
	// is trusted by default.
	//
	// Guardrail: an entry may never be a filesystem or drive root, a known
	// sensitive directory (system directories, the user home, the OS temp
	// dir), an ancestor of the workspace, or overlap the credential
	// deny-list. The rules are enforced at config load (see
	// ValidateTrustedExtraRoots) so no backend can silently degrade them.
	TrustedExtraRoots []string `json:"trusted_extra_roots,omitempty" jsonschema:"description=Additional absolute directories that bash may access alongside the workspace. The OS temporary directory is trusted by default. Filesystem and drive roots\\, system directories\\, the user home\\, and the OS temp dir are refused at config load."`

	Network *ToolBashNetwork `json:"network,omitempty" jsonschema:"description=Optional opt-in network egress policy for bash commands."`

	// SandboxMode selects kernel-enforced sandboxing of bash child
	// processes. "workspace" (default) confines the filesystem kernel-side
	// and degrades to in-process guards with a visible warning when the
	// primitives are unavailable; "strict" refuses to exec when
	// enforcement cannot attach; "off" uses in-process guards only.
	SandboxMode string `json:"sandbox_mode,omitempty" jsonschema:"enum=off,enum=workspace,enum=strict,description=Kernel-enforced sandbox for bash children: off, workspace (degrade with warning), or strict (refuse if unavailable). Default workspace."`

	// AutoEscalateCommands is an argv-verified allowlist of commands whose
	// sandbox-escalation requests are granted without prompting. It lets
	// trusted toolchains (git, gh, go, ...) keep working outside the
	// sandbox after a legitimate denial, while every other command still
	// gets the explicit per-escalation prompt. Entries follow the
	// permissions.allow_commands syntax ("git", "go build"); compound
	// commands match only when every program is covered. The list is
	// operator-only: a workspace may narrow it but never widen it.
	AutoEscalateCommands []string `json:"auto_escalate_commands,omitempty" jsonschema:"description=Commands whose sandbox escalations auto-approve without prompting (argv-verified; workspace may narrow, not widen)"`

	// SandboxLimits carries optional kernel resource caps applied to
	// sandboxed bash children. Zero values mean "no limit"; limits are
	// opt-in so an unset config can never break legitimate toolchains.
	SandboxLimits ToolBashLimits `json:"sandbox_limits,omitempty" jsonschema:"description=Optional kernel resource caps for sandboxed bash children (RLIMIT_NPROC / RLIMIT_FSIZE). Zero means no limit."`

	// TrustToolchainCaches, when true, adds the language-runtime cache
	// roots (npm, pip, cargo registry/git, maven repository, gradle
	// caches/wrapper) and the active GOMODCACHE to the bash tool's trusted
	// path set, for both the kernel sandbox and the in-process pathguard.
	// It defaults to true so everyday builds stay inside the sandbox
	// instead of raising escalation prompts; set it to false to route
	// cache access back through per-command escalation. Credential files
	// near the caches (cargo credentials, maven settings.xml,
	// gradle.properties) stay outside the trusted set; the standard
	// library is resolved through `go doc` and its source dirs are never
	// trusted.
	TrustToolchainCaches *bool `json:"trust_toolchain_caches,omitempty" jsonschema:"description=Trust the language-runtime cache roots and GOMODCACHE for bash path access. Default true; set false to force cache access through per-command sandbox escalation."`
}

// ToolBashLimits are the resource caps applied to sandboxed bash
// children (and MCP stdio servers). Values are validated at exec time;
// out-of-range values refuse the exec rather than silently weakening
// the sandbox.
type ToolBashLimits struct {
	// MaxProcs caps the per-user process/thread count while the sandboxed
	// child runs (RLIMIT_NPROC is enforced against the real UID's total).
	MaxProcs uint64 `json:"max_procs,omitempty" jsonschema:"description=Per-user RLIMIT_NPROC cap while the sandboxed child runs (0 = no limit)."`
	// MaxFileMB caps the size of files the child may create
	// (RLIMIT_FSIZE), in megabytes.
	MaxFileMB uint64 `json:"max_file_mb,omitempty" jsonschema:"description=Cap on the size of files the sandboxed child may create, in MB (RLIMIT_FSIZE). 0 = no limit."`
}

// Sandbox modes for ToolBash.SandboxMode.
const (
	SandboxModeOff       = "off"
	SandboxModeWorkspace = "workspace"
	SandboxModeStrict    = "strict"
)

// BashSandboxMode returns the validated sandbox mode, defaulting to
// workspace. Invalid values are treated as workspace so a typo can never
// silently disable the sandbox; the [sandbox] report surfaces what is
// actually active. Operators may still opt out explicitly with
// sandbox_mode: off.
func (t ToolBash) BashSandboxMode() string {
	switch strings.ToLower(t.SandboxMode) {
	case SandboxModeOff, SandboxModeWorkspace, SandboxModeStrict:
		return strings.ToLower(t.SandboxMode)
	default:
		return SandboxModeWorkspace
	}
}

// BashTrustToolchainCaches reports whether the configured policy trusts
// the language-runtime cache roots for bash path access. The default is
// true (unset trusts the caches) so baseline sandboxed builds reach their
// toolchain caches without an escalation prompt; operators may opt out
// explicitly. The cache list itself is owned by the sandbox layer
// (sandbox.LanguageCacheDirs) so the kernel spec and the in-process
// pathguard stay on one source of truth.
func (t ToolBash) BashTrustToolchainCaches() bool {
	return t.TrustToolchainCaches == nil || *t.TrustToolchainCaches
}

// BashSandboxLimits converts the configured resource caps into the
// sandbox layer's representation. Zero values mean "no limit"; range
// validation happens at exec time (see [sandbox.ResourceLimits.Validate]),
// so a bad value refuses the exec rather than silently weakening the
// sandbox.
func (t ToolBash) BashSandboxLimits() sandbox.ResourceLimits {
	return sandbox.ResourceLimits{
		MaxProcs:  t.SandboxLimits.MaxProcs,
		MaxFileMB: t.SandboxLimits.MaxFileMB,
	}
}

type ToolBashNetwork struct {
	Enabled         bool     `json:"enabled,omitempty" jsonschema:"description=Activate network egress policy for the bash tool. Default false."`
	AllowedCommands []string `json:"allowed_commands,omitempty" jsonschema:"description=Built-in network commands permitted when Enabled is true. Empty permits all built-in network commands."`
	HostAllowlist   []string `json:"host_allowlist,omitempty" jsonschema:"description=Hostnames FQDN suffixes or CIDR ranges permitted for outbound network commands. Empty permits any host not hard denied."`
}

type ToolLs struct {
	MaxDepth *int `json:"max_depth,omitempty" jsonschema:"description=Maximum depth for the ls tool,default=0,example=10"`
	MaxItems *int `json:"max_items,omitempty" jsonschema:"description=Maximum number of items to return for the ls tool,default=1000,example=100"`
}

// Limits returns the user-defined max-depth and max-items, or their defaults.
func (t ToolLs) Limits() (depth, items int) {
	return ptrValOr(t.MaxDepth, 0), ptrValOr(t.MaxItems, 0)
}

type ToolGrep struct {
	Timeout *time.Duration `json:"timeout,omitempty" jsonschema:"description=Timeout for the grep tool call,default=5s,example=10s"`
}

// GetTimeout returns the user-defined timeout or the default.
func (t ToolGrep) GetTimeout() time.Duration {
	return ptrValOr(t.Timeout, 5*time.Second)
}

// HookConfig defines a user-configured shell command that fires on a hook
// event (e.g. PreToolUse). This is a pure-data struct: matcher compilation
// is owned by hooks.Runner so a JSON round-trip, merge, or reload can't
// silently drop compiled state.
type HookConfig struct {
	// Friendly display name shown in the TUI. Falls back to Command when empty.
	Name string `json:"name,omitempty" jsonschema:"description=Friendly display name shown in the TUI for this hook"`
	// Regex pattern tested against the tool name. Empty means match all.
	Matcher string `json:"matcher,omitempty" jsonschema:"description=Regex pattern tested against the tool name. Empty means match all tools."`
	// Shell command to execute.
	Command string `json:"command" jsonschema:"required,description=Shell command to execute when the hook fires"`
	// Timeout in seconds. Default 30.
	Timeout int `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds for the hook command,default=30"`
}

// Observability holds OpenTelemetry configuration for distributed tracing
// and metrics export.
type Observability struct {
	// Endpoint is the OTLP endpoint to export traces and metrics to.
	// When empty, OTel is disabled (no-op).
	Endpoint string `json:"endpoint,omitempty" jsonschema:"description=OTLP endpoint for traces and metrics,example=otel-collector:4317"`

	// ServiceName is the name of the service in the OTel resource.
	ServiceName string `json:"service_name,omitempty" jsonschema:"description=Service name for OTel resource,example=phosphor"`

	// Protocol is the OTLP transport protocol: "grpc" (default) or "http/protobuf".
	Protocol string `json:"protocol,omitempty" jsonschema:"description=OTLP transport protocol,default=grpc,example=grpc"`

	// SamplingRate is the trace sampling rate between 0.0 and 1.0.
	SamplingRate float64 `json:"sampling_rate,omitempty" jsonschema:"description=Trace sampling rate,default=1.0,example=0.1"`

	// ResourceAttributes are additional attributes to attach to OTel spans and metrics.
	ResourceAttributes map[string]string `json:"resource_attributes,omitempty" jsonschema:"description=Additional OTel resource attributes"`

	// SensitiveMCPServers lists MCP server names whose tool results should
	// be redacted from OTel traces to prevent leakage of credentials,
	// secrets, or other sensitive data.
	SensitiveMCPServers []string `json:"sensitive_mcp_servers,omitempty" jsonschema:"description=MCP server names whose results should be redacted from traces,example=vault"`

	// CaptureInputMessages, when true, records the full chat history sent to
	// the model as the gen_ai.input.messages attribute on LLM spans. Default
	// is false — this attribute may contain PII and should only be enabled
	// with explicit opt-in.
	CaptureInputMessages bool `json:"capture_input_messages,omitempty" jsonschema:"description=Record full input messages (chat history) on LLM spans as gen_ai.input.messages,default=false"`

	// CaptureOutputMessages, when true, records the model's response as the
	// gen_ai.output.messages attribute on LLM spans. Default is false — this
	// attribute may contain PII and should only be enabled with explicit opt-in.
	CaptureOutputMessages bool `json:"capture_output_messages,omitempty" jsonschema:"description=Record model response on LLM spans as gen_ai.output.messages,default=false"`

	// OpenInference, when true, adds OpenInference (llm.*) attributes alongside
	// the standard gen_ai.* attributes on LLM spans. This is useful for
	// compatibility with backends like Arize Phoenix that use the OpenInference
	// attribute convention. Default is false.
	OpenInference bool `json:"open_inference,omitempty" jsonschema:"description=Add OpenInference llm.* attributes alongside gen_ai.* attributes,default=false"`

	// MemoryBuffer, when greater than zero, keeps the last N completed spans
	// in an in-process ring buffer that the phosphor_trace tool reads back.
	// Each entry is a compact summary (name, nesting, duration, status, a few
	// key attributes), so the cost is on the order of tens of kilobytes for
	// typical sizes. Off when unset.
	MemoryBuffer int `json:"memory_buffer,omitempty" jsonschema:"description=Number of recent spans kept in the in-memory ring for phosphor_trace,example=100"`
}

// DisplayName returns the hook name for display purposes. It returns Name
// when set, otherwise falls back to Command.
func (h *HookConfig) DisplayName() string {
	if h.Name != "" {
		return h.Name
	}
	return h.Command
}

// TimeoutDuration returns the hook timeout as a time.Duration, defaulting
// to 30s.
func (h *HookConfig) TimeoutDuration() time.Duration {
	if h.Timeout <= 0 {
		return 30 * time.Second
	}
	return time.Duration(h.Timeout) * time.Second
}

// Config holds the configuration for phosphor.
type Config struct {
	Schema string `json:"$schema,omitempty"`

	// We currently only support large/small as values here.
	Models map[SelectedModelType]SelectedModel `json:"models,omitempty" jsonschema:"description=Model configurations for different model types,example={\"large\":{\"model\":\"gpt-4o\",\"provider\":\"openai\"}}"`

	// Recently used models stored in the data directory config.
	RecentModels map[SelectedModelType][]SelectedModel `json:"recent_models,omitempty" jsonschema:"-"`

	// The providers that are configured
	Providers *csync.Map[string, ProviderConfig] `json:"providers,omitempty" jsonschema:"description=AI provider configurations"`

	MCP MCPs `json:"mcp,omitempty" jsonschema:"description=Model Context Protocol server configurations"`

	LSP LSPs `json:"lsp,omitempty" jsonschema:"description=Language Server Protocol configurations"`

	Options *Options `json:"options,omitempty" jsonschema:"description=General application options"`

	Permissions *Permissions `json:"permissions,omitempty" jsonschema:"description=Permission settings for tool usage"`

	Tools Tools `json:"tools,omitzero" jsonschema:"description=Tool configurations"`

	Hooks map[string][]HookConfig `json:"hooks,omitempty" jsonschema:"description=User-defined shell commands that fire on hook events (e.g. PreToolUse)"`

	Observability *Observability `json:"observability,omitempty" jsonschema:"description=OpenTelemetry observability configuration"`

	// Logging configures application-wide logging. When nil, logging is
	// disabled by default (safe). Users must explicitly opt-in.
	Logging *LoggingOptions `json:"logging,omitempty" jsonschema:"description=Logging configuration. When omitted, logging is disabled."`

	Services map[string]ServiceEntry `json:"services,omitempty" jsonschema:"description=Configuration for platform services"`

	Security *SecurityConfig `json:"security,omitempty" jsonschema:"description=Security manifest and governance options"`

	// WorkspaceSearch holds settings for the unified workspace search system
	// (FTS5 full-text).
	WorkspaceSearch *WorkspaceSearch `json:"workspace_search,omitempty" jsonschema:"description=Unified workspace search configuration"`

	// Memory holds settings for the first-party memory vault: the agent-facing
	// writer, the FTS5 recall tool, the always-injected Tier-A window, and the
	// write-approval gate.
	Memory *Memory `json:"memory,omitempty" jsonschema:"description=First-party memory vault configuration"`

	Agents map[string]Agent `json:"-"`
}

type ServiceEntry struct {
	Enabled            bool       `json:"enabled" jsonschema:"description=Whether the service is enabled"`
	Port               int        `json:"port,omitempty" jsonschema:"description=Port number for network services"`
	Host               string     `json:"host,omitempty" jsonschema:"description=Host address to bind to"`
	Auth               AuthConfig `json:"auth,omitempty" jsonschema:"description=Authentication configuration"`
	AcceptSystemPrompt bool       `json:"accept_system_prompt,omitempty" jsonschema:"description=Whether to accept system prompts from API clients (OpenAI-compatible API only)"`
	LogRequestBody     bool       `json:"log_request_body,omitempty" jsonschema:"description=Log raw request bodies at Debug level (useful for debugging client compatibility, contains user prompts)"`
	JobsDirectory      string     `json:"jobs_directory,omitempty" jsonschema:"description=Directory where cron jobs are stored"`
}

type AuthConfig struct {
	Type string `json:"type" jsonschema:"description=Auth type: none or bearer,enum=none,enum=bearer"`
	Key  string `json:"key,omitempty" jsonschema:"description=Bearer token or key"`
}

type AllowedEgressConfig struct {
	HTTP     bool `json:"http,omitempty" jsonschema:"description=Allow HTTP API service egress"`
	Discord  bool `json:"discord,omitempty" jsonschema:"description=Allow Discord bot egress"`
	Slack    bool `json:"slack,omitempty" jsonschema:"description=Allow Slack bot egress"`
	Telegram bool `json:"telegram,omitempty" jsonschema:"description=Allow Telegram bot egress"`
}

type SecurityConfig struct {
	AllowedEgress AllowedEgressConfig `json:"allowed_egress,omitempty" jsonschema:"description=Permitted outbound platforms"`
	ToolBlacklist []string            `json:"tool_blacklist,omitempty" jsonschema:"description=List of tools to block"`
	ReadOnly      bool                `json:"read_only,omitempty" jsonschema:"description=Force read-only mode"`
	// DisableYolo pins YOLO mode off for every workspace: the --yolo flag,
	// the ctrl+y toggle, and headless/backend requests cannot enable
	// permission-request skipping while it is pinned. It is operator-only —
	// built from the trusted (global) config floor, and a workspace file can
	// never unset it. Unattended cron jobs refuse to run while it is pinned,
	// since a job that cannot skip prompts would park on one nobody answers.
	// Tri-state: nil means yolo is allowed (the default).
	DisableYolo *bool `json:"disable_yolo,omitempty" jsonschema:"description=Pin YOLO mode off for all workspaces (operator-only),defaults=false"`
	// RedactOutgoingSecrets is the last-resort secret mask applied to the exact
	// message payload sent to the provider. Tri-state: nil means enabled (the
	// secure default); set it to false only to opt out.
	RedactOutgoingSecrets *bool `json:"redact_outgoing_secrets,omitempty" jsonschema:"description=Last-resort secret mask on the provider request body,defaults=true"`
	// RedactOutgoingPII masks PII (email/ssn/phone/ip/credit-card) on the
	// provider request body. Tri-state: nil means disabled because the heuristics
	// false-positive on ordinary code; set it to true to opt in.
	RedactOutgoingPII *bool `json:"redact_outgoing_pii,omitempty" jsonschema:"description=Mask PII on the provider request body,defaults=false"`
	// RedactSensitiveFiles is the path-based whole-value redaction applied when the
	// agent reads a sensitive file (.env and friends, credentials/keys): the
	// assignment keys are kept but the values become a non-reusable sentinel.
	// Tri-state: nil means enabled (the secure default); set it to false only to
	// opt out. The core .env family is always sensitive; SensitiveFilePatterns can
	// only extend the set, never remove it.
	RedactSensitiveFiles *bool `json:"redact_sensitive_files,omitempty" jsonschema:"description=Whole-value redaction when reading .env/credentials/keys,defaults=true"`
	// SensitiveFilePatterns extends the default sensitive-file glob set for the
	// read-path whole-value redaction. Entries are matched case-insensitively,
	// either against the file base name (no slash) or the whole slash path.
	SensitiveFilePatterns []string `json:"sensitive_file_patterns,omitempty" jsonschema:"description=Extra globs treated as sensitive files (extends the default set)"`
	// TokenizeSecrets turns reversible-by-id tokenization on. When on, the read
	// path emits <secret:kind:id> tokens instead of static sentinels and the
	// original value is restored only when the agent writes to a trusted
	// sensitive file (an .env round-trip). Tri-state: nil means disabled (the
	// default keeps the shipped non-reusable sentinels, which are already safe).
	TokenizeSecrets *bool `json:"tokenize_secrets,omitempty" jsonschema:"description=Reversible-by-id tokenization of redacted secrets for trusted .env round-trips,defaults=false"`
	// CodeFileFalsePositiveMode suppresses the low-precision generic KEY=value /
	// "apiKey":"value" detector family when a scan is known to be reading source
	// code, keeping the high-precision vendor-prefix, PEM, JWT and connection-
	// string checks. Tri-state: nil means enabled (the secure, low-noise default).
	CodeFileFalsePositiveMode *bool `json:"code_file_false_positive_mode,omitempty" jsonschema:"description=Skip generic KEY=value detectors when reading source code,defaults=true"`
	// WireSecretRedactionForce keeps the last-resort secret mask on the provider
	// request body even if redact_outgoing_secrets is turned off: the provider
	// wire is a hard boundary. Tri-state: nil means enabled; set it to false only
	// to allow fully disabling wire secret masking (in which case
	// redact_outgoing_secrets alone governs it).
	WireSecretRedactionForce *bool `json:"wire_secret_redaction_force,omitempty" jsonschema:"description=Always mask secrets on the provider request body,defaults=true"`
	// RedactJSONKeys enables the structured-JSON key-drop layer for JSON-producing
	// tool results (MCP servers and JSON-emitting CLIs). When a tool result is a
	// whole JSON document, any field whose key is itself secret-shaped
	// (SecretString, SessionToken, *_api_key, *_secret, ...) has its value dropped
	// by key name, which is cheaper and lower on false positives than value
	// scanning. It is a complement to the value scanner, which still runs.
	// Tri-state: nil means enabled (the secure, low-noise default).
	RedactJSONKeys *bool `json:"redact_json_keys,omitempty" jsonschema:"description=Drop secret-named fields from JSON tool results by key,defaults=true"`
	// JSONSecretKeys extends the built-in set of JSON object keys whose value is
	// dropped by the key-drop layer. Entries are matched case-insensitively against
	// the object key. It may only add to the built-in set, never remove from it.
	JSONSecretKeys []string `json:"json_secret_keys,omitempty" jsonschema:"description=Extra JSON object keys whose value is dropped from JSON tool results"`
	// LearnedSecretMemory enables the hashed learned-secret memory: when the
	// detector flags a value as a genuine secret, its keyed hash (HMAC, never the
	// plaintext) is remembered for the session so the same value is recognised and
	// scrubbed on every later appearance, including where a per-context
	// false-positive rule would otherwise spare it (e.g. a generic KEY=value hit on
	// a source file). Tri-state: nil means enabled (the secure, low-noise default).
	LearnedSecretMemory *bool `json:"learned_secret_memory,omitempty" jsonschema:"description=Remember detected secrets by keyed hash and scrub them on reappearance,defaults=true"`
	// EgressIsolation is the opt-in architectural credential-isolation tier (Phase 11).
	// When enabled, detected credentials are sealed into encrypted sentinels in the
	// agent's context and resolved only by a loopback egress broker at an
	// allowlisted HTTPS hop, so a prompt-injected agent cannot move a real secret even
	// if it tried to. It is off by default; the detection/redaction tiers stay on.
	EgressIsolation *EgressIsolationConfig `json:"egress_isolation,omitempty" jsonschema:"description=Opt-in encrypted secret sentinels plus a brokered host-scoped egress proxy"`
}

// EgressIsolationConfig configures the opt-in architectural egress-isolation tier.
// Everything here is inert until Enabled is set; the shipped default is off so the
// behavior of a normal Phosphor session is unchanged.
type EgressIsolationConfig struct {
	// Enabled turns the tier on. Off by default (an explicit opt-in).
	Enabled bool `json:"enabled,omitempty" jsonschema:"description=Turn on encrypted sentinels plus the brokered egress path,defaults=false"`
	// HTTPSOnly rejects any egress scheme other than https at the broker. Tri-state:
	// nil means enabled.
	HTTPSOnly *bool `json:"https_only,omitempty" jsonschema:"description=Allow only https through the egress broker,defaults=true"`
	// SealDetectedSecrets makes the read path emit a sealed sentinel (rather than the
	// plain non-reusable one) for a detected credential, so the agent can still
	// round-trip it through the broker. Only effective when Enabled is on. Tri-state:
	// nil means enabled.
	SealDetectedSecrets *bool `json:"seal_detected_secrets,omitempty" jsonschema:"description=Emit encrypted sentinels for detected credentials so the broker can resolve them,defaults=true"`
	// AllowedHosts is the egress destination allowlist the broker enforces. Deny-by-
	// default: an empty list permits no destination.
	AllowedHosts []string `json:"allowed_hosts,omitempty" jsonschema:"description=Hosts the egress broker may resolve sentinels toward (deny by default)"`
	// DeniedHosts is the egress destination blocklist. Checked before AllowedHosts,
	// so a host matching both is denied. Uses the same glob/subdomain matching as
	// AllowedHosts.
	DeniedHosts []string `json:"denied_hosts,omitempty" jsonschema:"description=Hosts the egress broker refuses even if otherwise allowed"`
	// DefaultPolicy controls behavior when AllowedHosts is empty. Empty or "deny"
	// preserves the fail-closed default (deny all); "allow" opts into open egress
	// with only the blocklist and protocol guards applied.
	DefaultPolicy string `json:"default_policy,omitempty" jsonschema:"description=Behavior when allowed_hosts is empty: deny (default) or allow"`
	// DenyPrivateIPs refuses literal-IP destinations in the loopback/private/link-
	// local/metadata ranges even if allowlisted. Tri-state: nil means enabled.
	DenyPrivateIPs *bool `json:"deny_private_ips,omitempty" jsonschema:"description=Refuse private and reserved IP destinations at the broker,defaults=true"`
	// MaxBodyBytes bounds the request body the broker buffers to resolve sentinels.
	// Zero means the built-in default.
	MaxBodyBytes int64 `json:"max_body_bytes,omitempty" jsonschema:"description=DoS bound on a buffered egress request body"`
	// RouteSubprocesses makes the bash child process inherit the broker as
	// HTTP_PROXY/HTTPS_PROXY so a network-allowed CLI's egress is gated by the
	// destination allowlist. Only effective when Enabled is on. Tri-state: nil means
	// enabled.
	RouteSubprocesses *bool `json:"route_subprocesses,omitempty" jsonschema:"description=Route the bash child process through the egress broker,defaults=true"`
	// UpstreamProxy chains the broker's egress through a corporate proxy (CONNECT
	// forwarding). Reserved for a future release: the value is validated and stored
	// but has no effect until upstream chaining is implemented. Credentials must
	// arrive via file/secret reference — inline user:pass@ userinfo is rejected at
	// load so it can never leak into stored config.
	UpstreamProxy string `json:"upstream_proxy,omitempty" jsonschema:"description=Corporate upstream proxy the broker chains through (reserved; validation active, behavior inactive)"`
	// CABundle is a path to extra trust anchors the broker uses when dialing
	// upstream (corporate TLS-intercepting proxies present their own CA).
	// Reserved for a future release: validated at load, no effect until the
	// broker's TLS dialers consult it.
	CABundle string `json:"ca_bundle,omitempty" jsonschema:"description=Extra CA bundle for upstream proxy TLS (reserved; validation active, behavior inactive)"`
}

// ValidateEgressUpstreamProxy rejects inline credentials in upstream proxy
// URLs and non-absolute CA bundle paths. It is invoked from config load; the
// fields themselves stay inert until upstream chaining ships.
func (e *EgressIsolationConfig) ValidateEgressUpstreamProxy() error {
	if e == nil {
		return nil
	}
	if e.UpstreamProxy != "" {
		u, err := url.Parse(e.UpstreamProxy)
		if err != nil {
			return fmt.Errorf("egress.upstream_proxy: invalid url: %w", err)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("egress.upstream_proxy: scheme must be http or https, got %q", u.Scheme)
		}
		if u.User != nil {
			return fmt.Errorf("egress.upstream_proxy: inline credentials are rejected; " +
				"reference them via file/secret instead")
		}
	}
	if e.CABundle != "" && !filepath.IsAbs(e.CABundle) {
		return fmt.Errorf("egress.ca_bundle: must be an absolute path, got %q", e.CABundle)
	}
	if e.DefaultPolicy != "" && e.DefaultPolicy != "deny" && e.DefaultPolicy != "allow" {
		return fmt.Errorf("egress.default_policy: must be \"deny\" or \"allow\", got %q", e.DefaultPolicy)
	}
	return nil
}

// DefaultSensitiveFilePatterns is the built-in set the read path treats as
// sensitive for whole-value redaction: the .env family, dotenv-style rc files,
// GCP/ADC-style credential JSON, and opaque private-key material. It is always
// active; SensitiveFilePatterns may only add to it. Globs with no slash match
// the file base name, globs with a slash match the whole slash-normalized path.
var DefaultSensitiveFilePatterns = []string{
	// dotenv family (mechanism A whole-value redaction by KEY=value shape).
	".env", ".env.*", "*.env",
	".npmrc", ".netrc", "_netrc", ".git-credentials",
	// direnv setup file is MIXED tier (see the classifier): sensitive, but known
	// harmless keys stay visible.
	".envrc",
	// credential JSON (GCP service accounts, ADC-style files).
	"credentials*.json", "*service-account*.json", "secrets.*",
	// Kubernetes service-account token (projected SA token volume); the
	// mount directory is standard on every cluster. Base name alone is
	// too generic, so this is anchored on the canonical path. The
	// absolute variant is required for real cluster mounts, which the
	// slash-glob cannot match at the volume root.
	"*/kubernetes.io/serviceaccount/token",
	"/var/run/secrets/kubernetes.io/serviceaccount/token",
	// Process environment blocks readable through /proc on hosts with
	// permissive ptrace policy; anchored on /proc so the basename
	// alone does not trigger. Covers both the PID and per-thread
	// (task/TID) forms.
	"/proc/*/environ", "/proc/*/task/*/environ",
	// opaque private-key material (whole content is the secret).
	"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "*.pem", "*.p12", "*.pfx",
}

// ShouldRedactSensitiveFiles reports whether the path-based whole-value
// read redaction is on. The secure default is on: a nil Security block or a nil
// field both mean enabled.
func (c Config) ShouldRedactSensitiveFiles() bool {
	if c.Security == nil || c.Security.RedactSensitiveFiles == nil {
		return true
	}
	return *c.Security.RedactSensitiveFiles
}

// ShouldTokenizeSecrets reports whether reversible-by-id tokenization is on. The
// default is off: the shipped non-reusable sentinels are already safe, so this is
// an explicit opt-in for the trusted .env round-trip flow.
func (c Config) ShouldTokenizeSecrets() bool {
	return c.Security != nil && c.Security.TokenizeSecrets != nil && *c.Security.TokenizeSecrets
}

// ShouldCodeFileFalsePositiveMode reports whether the code-file false-positive
// suppression is on. The secure, low-noise default is on; a nil field keeps it on.
func (c Config) ShouldCodeFileFalsePositiveMode() bool {
	if c.Security == nil || c.Security.CodeFileFalsePositiveMode == nil {
		return true
	}
	return *c.Security.CodeFileFalsePositiveMode
}

// ShouldForceWireSecretRedaction reports whether the provider-boundary secret mask
// is forced on regardless of redact_outgoing_secrets. The secure default is on; a
// nil field keeps it on.
func (c Config) ShouldForceWireSecretRedaction() bool {
	if c.Security == nil || c.Security.WireSecretRedactionForce == nil {
		return true
	}
	return *c.Security.WireSecretRedactionForce
}

// ShouldRedactJSONKeys reports whether the structured-JSON key-drop layer for
// JSON-producing tool results is on. The secure, low-noise default is on; a nil
// field keeps it on.
func (c Config) ShouldRedactJSONKeys() bool {
	if c.Security == nil || c.Security.RedactJSONKeys == nil {
		return true
	}
	return *c.Security.RedactJSONKeys
}

// ShouldLearnedSecretMemory reports whether the hashed learned-secret memory is
// on. The secure, low-noise default is on: it stores only keyed hashes of values
// already judged sensitive and never the plaintext, so it cannot introduce a
// false block. A nil field keeps it on.
func (c Config) ShouldLearnedSecretMemory() bool {
	if c.Security == nil || c.Security.LearnedSecretMemory == nil {
		return true
	}
	return *c.Security.LearnedSecretMemory
}

// ShouldEnableEgressIsolation reports whether the opt-in architectural
// credential-isolation tier is on. The default is off: it is an explicit operator
// opt-in, and a nil Security block or nil field leaves it off.
func (c Config) ShouldEnableEgressIsolation() bool {
	return c.Security != nil && c.Security.EgressIsolation != nil && c.Security.EgressIsolation.Enabled
}

// ShouldEgressHTTPSONly reports whether the broker restricts egress to https. When
// the tier is configured but the field is unset it is on (the secure default).
func (c Config) ShouldEgressHTTPSONly() bool {
	if c.Security == nil || c.Security.EgressIsolation == nil || c.Security.EgressIsolation.HTTPSOnly == nil {
		return true
	}
	return *c.Security.EgressIsolation.HTTPSOnly
}

// ShouldSealDetectedSecrets reports whether the read path should emit a sealed
// sentinel for a detected credential. It is on by default when the tier is
// configured, but has no effect unless ShouldEnableEgressIsolation is also true.
func (c Config) ShouldSealDetectedSecrets() bool {
	if c.Security == nil || c.Security.EgressIsolation == nil || c.Security.EgressIsolation.SealDetectedSecrets == nil {
		return true
	}
	return *c.Security.EgressIsolation.SealDetectedSecrets
}

// EffectiveEgressAllowedHosts is the broker's destination allowlist. An empty result
// denies every destination (deny-by-default).
func (c Config) EffectiveEgressAllowedHosts() []string {
	if c.Security == nil || c.Security.EgressIsolation == nil {
		return nil
	}
	return c.Security.EgressIsolation.AllowedHosts
}

// EffectiveEgressDeniedHosts is the broker's destination blocklist. Checked before
// AllowedHosts, so a host matching both is denied.
func (c Config) EffectiveEgressDeniedHosts() []string {
	if c.Security == nil || c.Security.EgressIsolation == nil {
		return nil
	}
	return c.Security.EgressIsolation.DeniedHosts
}

// EgressDefaultPolicy is the broker's default policy when AllowedHosts is empty.
// Empty or "deny" preserves fail-closed behavior; "allow" opts into open egress.
func (c Config) EgressDefaultPolicy() string {
	if c.Security == nil || c.Security.EgressIsolation == nil {
		return ""
	}
	return c.Security.EgressIsolation.DefaultPolicy
}

// ShouldDenyEgressPrivateIPs reports whether the broker refuses private and reserved
// IP destinations. On by default when the tier is configured.
func (c Config) ShouldDenyEgressPrivateIPs() bool {
	if c.Security == nil || c.Security.EgressIsolation == nil || c.Security.EgressIsolation.DenyPrivateIPs == nil {
		return true
	}
	return *c.Security.EgressIsolation.DenyPrivateIPs
}

// EgressMaxBodyBytes is the broker's buffered-body DoS bound; zero means the built-in
// default.
func (c Config) EgressMaxBodyBytes() int64 {
	if c.Security == nil || c.Security.EgressIsolation == nil {
		return 0
	}
	return c.Security.EgressIsolation.MaxBodyBytes
}

// ShouldRouteEgressSubprocesses reports whether the bash child process should be
// pointed at the broker via HTTP_PROXY/HTTPS_PROXY. On by default when the tier is
// configured; no effect unless the tier is enabled.
func (c Config) ShouldRouteEgressSubprocesses() bool {
	if c.Security == nil || c.Security.EgressIsolation == nil || c.Security.EgressIsolation.RouteSubprocesses == nil {
		return true
	}
	return *c.Security.EgressIsolation.RouteSubprocesses
}

// EffectiveJSONSecretKeys is the operator-added set of JSON object keys to drop
// from JSON tool results, on top of the built-in set the tools package owns.
func (c Config) EffectiveJSONSecretKeys() []string {
	if c.Security == nil {
		return nil
	}
	return c.Security.JSONSecretKeys
}

// EffectiveSensitiveFilePatterns is the default sensitive set plus any operator
// additions, de-duplicated while preserving order.
func (c Config) EffectiveSensitiveFilePatterns() []string {
	var extra []string
	if c.Security != nil {
		extra = c.Security.SensitiveFilePatterns
	}
	if len(extra) == 0 {
		return DefaultSensitiveFilePatterns
	}
	out := make([]string, 0, len(DefaultSensitiveFilePatterns)+len(extra))
	seen := make(map[string]bool, len(DefaultSensitiveFilePatterns)+len(extra))
	for _, p := range append(append([]string{}, DefaultSensitiveFilePatterns...), extra...) {
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// WorkspaceSearch holds settings for the unified workspace search system
// containing the FTS5 full-text configuration.
type WorkspaceSearch struct {
	FullText *FullTextIndex `json:"fulltext,omitempty"`
}

// FullTextIndex holds settings for the FTS5-based workspace search.
type FullTextIndex struct {
	Enabled bool `json:"enabled" jsonschema:"description=Enable FTS5 workspace indexing,default=false"`
	// AutoIndex is tri-state: when nil it follows Enabled (turning the
	// feature on also keeps the index fresh automatically, since tree-sitter
	// indexing is cheap); set it explicitly to true/false to override.
	AutoIndex       *bool    `json:"auto_index,omitempty" jsonschema:"description=Auto-update index on file changes; defaults to the Enabled value when unset"`
	DebounceMs      int      `json:"debounce_ms,omitempty" jsonschema:"description=Debounce interval in milliseconds,default=2000"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty" jsonschema:"description=Glob patterns to exclude from indexing"`
	MaxFileSize     int      `json:"max_file_size,omitempty" jsonschema:"description=Maximum file size in bytes to index (0 = unlimited),default=1048576"`
	MaxConcurrent   int      `json:"max_concurrent,omitempty" jsonschema:"description=Max goroutines for a full index build (0 = derive from CPU count),default=0"`
	YieldEvery      int      `json:"yield_every,omitempty" jsonschema:"description=Files between cooperative scheduler yields during a build (0 = default 64),default=0"`
	// IndexDocuments is tri-state: when nil, office documents (PDF, DOCX,
	// XLSX, PPTX) are extracted and indexed into docs_fts; set it to false to
	// keep treating them as binary and skip them outright.
	IndexDocuments *bool `json:"index_documents,omitempty" jsonschema:"description=Extract and index office documents (PDF/DOCX/XLSX/PPTX) into the document tier,default=true"`
}

// IndexDocumentsEnabled resolves the tri-state IndexDocuments flag. When it is
// unset, office documents are indexed by default.
func (f *FullTextIndex) IndexDocumentsEnabled() bool {
	if f == nil {
		return true
	}
	if f.IndexDocuments != nil {
		return *f.IndexDocuments
	}
	return true
}

// AutoIndexEnabled resolves the tri-state AutoIndex against Enabled so the
// feature stays fresh automatically whenever it is turned on.
func (f *FullTextIndex) AutoIndexEnabled() bool {
	if f == nil {
		return false
	}
	if f.AutoIndex != nil {
		return *f.AutoIndex
	}
	return f.Enabled
}

// Memory holds the settings for the first-party memory vault. It is the human-
// edited intent layer (the dial plus a closed named menu); the learned, per-bucket
// gate state lives in the derived memory.db and is never hand-edited here.
type Memory struct {
	// Enabled is tri-state: nil means on-by-default, so the feature ships enabled
	// and only an explicit false turns it off.
	Enabled *bool `json:"enabled,omitempty" jsonschema:"description=Turn the memory vault on or off; defaults to on"`
	// Provider selects the active backend. Only "builtin" ships; "off" disables.
	Provider string `json:"provider,omitempty" jsonschema:"description=Active memory backend,default=builtin"`
	// AutoIndex is tri-state; when nil it follows Enabled so the derived index
	// stays fresh whenever the feature is on.
	AutoIndex *bool `json:"auto_index,omitempty" jsonschema:"description=Refresh the memory index on vault changes; defaults to the Enabled value when unset"`

	// Ask is the one dial most people ever touch: the write-approval posture.
	Ask string `json:"ask,omitempty" jsonschema:"description=Write-approval posture: ask | balanced | auto,default=balanced"`
	// Adaptive lets the learned per-bucket layer shape around the dial.
	Adaptive *bool `json:"adaptive,omitempty" jsonschema:"description=Let learned per-bucket thresholds shape around the ask dial,default=true"`
	// MinSamples is the cold-start floor: a bucket stays conservative until it has
	// this many feedback events.
	MinSamples int `json:"min_samples,omitempty" jsonschema:"description=Feedback events a bucket needs before the adaptive layer may act on it,default=5"`
	// MaxAsksPerTurn caps how many confirmations a single turn may raise so a
	// cautious agent cannot become a parrot that blocks the task.
	MaxAsksPerTurn int `json:"max_asks_per_turn,omitempty" jsonschema:"description=Maximum write confirmations per turn,default=1"`

	// Confirm/Ignore/Untunable name categories from a CLOSED menu (memory.Categories).
	// A value off the menu is a load-time validation error with a "did you mean",
	// never a silent no-op, so a typo cannot leave a user believing they are protected.
	Confirm   []string `json:"confirm,omitempty" jsonschema:"description=Named categories that must always be confirmed"`
	Ignore    []string `json:"ignore,omitempty" jsonschema:"description=Named categories that never need confirming"`
	Untunable []string `json:"untunable,omitempty" jsonschema:"description=Categories the gate may never silence, regardless of the dial"`

	// ProactiveRecall decides whether a session start also pays a small names-only
	// active-threads hint so a keyword-less "continue where I left off" resolves.
	ProactiveRecall string `json:"proactive_recall,omitempty" jsonschema:"description=Session-start recall posture: off | hint | on,default=hint"`
	// ThreadHintLines caps the names-only hint; nil keeps the built-in default.
	ThreadHintLines *int `json:"thread_hint_lines,omitempty" jsonschema:"description=Maximum lines in the session-start thread hint"`
	// CrossSession decides whether recall may pull labelled distillates from other
	// sessions. The working set (todos/goal/plan) is a hard fence regardless.
	CrossSession string `json:"cross_session,omitempty" jsonschema:"description=Cross-session recall: isolated | related | transcript,default=related"`
	// RelatedMinConfidence is the relevance floor below which a cross-session hit is
	// mentioned rather than auto-pulled.
	RelatedMinConfidence float64 `json:"related_min_confidence,omitempty" jsonschema:"description=Minimum confidence to auto-pull a cross-session distillate,default=0.55"`
	// HumanEdits decides whether a human edit to an entry body overrides the agent's.
	HumanEdits string `json:"human_edits,omitempty" jsonschema:"description=authoritative | advisory,default=authoritative"`

	// AllowNonPrimaryWrites is the only loosening of the primary-context write fence;
	// off by default so a subagent or cron run cannot contaminate the shared vault.
	AllowNonPrimaryWrites *bool `json:"allow_non_primary_writes,omitempty" jsonschema:"description=Let non-primary agent contexts write memories; off by default"`

	// Prose is the kill switch for the write-time keyword/tag enrichment behind the
	// phosphor_prose build gate. Only meaningful in a build made with
	// -tags phosphor_prose; the default build runs the deterministic stand-in
	// regardless, so nil simply means "on if this binary linked the runtime".
	Prose *bool `json:"prose,omitempty" jsonschema:"description=Enable prose-based keyword and tag enrichment; only meaningful in a phosphor_prose build"`

	// Distill is the off-by-default tri-state for end-of-session distillation: when
	// the summarizer runs, it may additionally emit candidate Tier-B memories as a
	// side product so decisions survive window compaction. Off unless set true, so
	// the shipped build spends no model token on it and proposes nothing. When on,
	// it proposes pending drafts only and is skipped below RateLimitFloorPct.
	Distill *bool `json:"distill,omitempty" jsonschema:"description=Ride the summarizer to propose pending candidate memories so decisions survive compaction; off by default"`

	// Token/lean caps: the always-injected block is byte-capped so memory can never
	// out-grow its share of the window regardless of corpus size.
	MaxInjectBytes   int     `json:"max_inject_bytes,omitempty" jsonschema:"description=Hard byte ceiling on the whole injected memory block; values above 32768 are clamped to that ceiling,default=8192"`
	MaxUnusedDays    int     `json:"max_unused_days,omitempty" jsonschema:"description=Entries unused this long age to cold,default=90"`
	PromoteThreshold float64 `json:"promote_threshold,omitempty" jsonschema:"description=hot_score an entry must reach to be considered for Tier A,default=1.0"`
	// AutoPromote is the tri-state gate on the hot_score path into the injected
	// window. On when unset, because promotion is index arithmetic and spends no
	// model call. Set it false and Tier A becomes pins-only, which is the posture
	// to pull into while hand-tuning a vault or when you do not want the recall
	// signal steering the standing window.
	AutoPromote *bool `json:"auto_promote,omitempty" jsonschema:"description=Let high-scoring entries promote themselves into the always-injected window; false means pins only,default=true"`
	// AutoPromoteMinTrust is the trust floor the automatic path must clear no matter
	// how hot a non-pinned entry runs. Only user confirmation raises trust to 0.8
	// above the unreviewed 0.5 default, so the shipped floor means unreviewed
	// content structurally cannot self-inject into every prompt. 0 means unset.
	AutoPromoteMinTrust float64 `json:"auto_promote_min_trust,omitempty" jsonschema:"description=Trust a non-pinned entry needs to auto-promote; only confirmed entries reach 0.8,default=0.75"`
	// AutoPromoteSharePct caps the percent of max_inject_bytes the automatic
	// (non-pinned) entries may claim between them, leaving the rest to pins, so a
	// recall-flood can never evict the curated pinned window no matter how high it
	// scores. 0 means unset; values at or above 100 remove the cap.
	AutoPromoteSharePct int `json:"auto_promote_share_pct,omitempty" jsonschema:"description=Percent of the injected byte budget the automatic (non-pinned) path may claim at most,default=50"`
	// Integrity seals each memory entry with a keyed digest so the index can refuse
	// to inject or recall a row whose machine-authored content was changed outside a
	// system write. It is on by default: the tamper-evidence it gives the SQLite
	// copy is what makes the derived index safe to trust beside the markdown, and
	// the derived index lives in the workspace where anything that can write the
	// project can write it. Turning it on mints a signing key whose safekeeping is
	// the operator's (export it with /memory key and store it like any other
	// secret, since losing it oracles the seal); the first creation is announced so
	// the recovery phrase gets taken. Existing entries are sealed once, the first
	// time their bank is opened under the seal. Set it false to opt out.
	Integrity         *bool          `json:"integrity,omitempty" jsonschema:"description=Seal memory entries with a keyed digest so tampered content is refused; on by default"`
	RateLimitFloorPct float64        `json:"rate_limit_floor_pct,omitempty" jsonschema:"description=Skip model-spending memory work below this remaining-budget percent,default=10"`
	Budgets           map[string]int `json:"budgets,omitempty" jsonschema:"description=Per-slot character budgets keyed by slot name"`
	// WriteRetries is how often a contended memory write is replayed after the
	// index reports the lock held elsewhere, with backoff between attempts. Raise
	// it on a shared or slow disk where several Phosphor instances index the same
	// workspace; lower it to fail a contended write fast.
	WriteRetries int `json:"write_retries,omitempty" jsonschema:"description=Times a contended memory write is replayed against another instance holding the index lock,default=24"`
}

// EnabledOrAuto reports whether the memory feature is on. An unset Enabled is on,
// and the provider name "off"/"none" forces it off.
func (m *Memory) EnabledOrAuto() bool {
	if m == nil {
		return true
	}
	switch strings.ToLower(m.Provider) {
	case "off", "none":
		return false
	}
	if m.Enabled != nil {
		return *m.Enabled
	}
	return true
}

// AutoIndexEnabled resolves the tri-state AutoIndex against EnabledOrAuto so the
// derived index stays fresh whenever the feature is on. An absent block follows the
// shipped-on default, unlike the code index which ships off.
func (m *Memory) AutoIndexEnabled() bool {
	if m == nil {
		return true
	}
	if m.AutoIndex != nil {
		return *m.AutoIndex
	}
	return m.EnabledOrAuto()
}

// ThreadHintLinesOr returns the configured thread-hint cap, or def when unset.
func (m *Memory) ThreadHintLinesOr(def int) int {
	if m == nil || m.ThreadHintLines == nil {
		return def
	}
	return *m.ThreadHintLines
}

// DistillEnabled is the tri-state gate on end-of-session distillation. Unlike the
// rest of the feature it is off when unset, because it is the one memory path that
// is permitted to spend a model call; a feature that has to be explicitly asked to
// pay inference ships with the ask unanswered.
func (m *Memory) DistillEnabled() bool {
	return m != nil && m.EnabledOrAuto() && m.Distill != nil && *m.Distill
}

// IntegrityEnabled is the tri-state gate on the memory tamper seal. It is on when
// unset, like the feature itself: the sealed index is the posture the memory system
// is built to run under, and the key-custody duty that once argued for the ask is
// answered by announcing the key's first creation instead of withholding the seal
// until someone thinks to ask. The gate still rides the feature switch, and an
// explicit false is a real opt-out.
func (m *Memory) IntegrityEnabled() bool {
	return m != nil && m.EnabledOrAuto() && (m.Integrity == nil || *m.Integrity)
}

func (c *Config) EnabledProviders() []ProviderConfig {
	var enabled []ProviderConfig
	for p := range c.Providers.Seq() {
		if !p.Disable {
			enabled = append(enabled, p)
		}
	}
	return enabled
}

// IsConfigured  return true if at least one provider is configured
func (c *Config) IsConfigured() bool {
	return len(c.EnabledProviders()) > 0
}

func (c *Config) GetModel(provider, model string) *catwalk.Model {
	if providerConfig, ok := c.Providers.Get(provider); ok {
		for _, m := range providerConfig.Models {
			if m.ID == model {
				return &m
			}
		}
	}
	return nil
}

func (c *Config) GetProviderForModel(modelType SelectedModelType) *ProviderConfig {
	model, ok := c.Models[modelType]
	if !ok {
		return nil
	}
	if providerConfig, ok := c.Providers.Get(model.Provider); ok {
		return &providerConfig
	}
	return nil
}

func (c *Config) GetModelByType(modelType SelectedModelType) *catwalk.Model {
	model, ok := c.Models[modelType]
	if !ok {
		return nil
	}
	return c.GetModel(model.Provider, model.Model)
}

func (c *Config) LargeModel() *catwalk.Model {
	model, ok := c.Models[SelectedModelTypeLarge]
	if !ok {
		return nil
	}
	return c.GetModel(model.Provider, model.Model)
}

func (c *Config) SmallModel() *catwalk.Model {
	model, ok := c.Models[SelectedModelTypeSmall]
	if !ok {
		return nil
	}
	return c.GetModel(model.Provider, model.Model)
}

const maxRecentModelsPerType = 5

func allToolNames() []string {
	return []string{
		"agent",
		"bash",
		"phosphor_info",
		"phosphor_logs",
		"phosphor_trace",
		"job_output",
		"job_kill",
		"download",
		"edit",
		"multiedit",
		"update_goal",
		"lsp_diagnostics",
		"lsp_references",
		"lsp_restart",
		"fetch",
		"agentic_fetch",
		"git",
		"gh",
		"glob",
		"grep",
		"scan_secrets",
		"ls",
		"structural_search",
		"reload_queries",
		"sourcegraph",
		"workspace_search",
		"memory",
		"memory_search",
		"memory_read",
		"todos",
		"view",
		"write",
		"append",
		"list_mcp_resources",
		"read_mcp_resource",
		"tool_search",
	}
}

func resolveAllowedTools(allTools []string, disabledTools []string) []string {
	if disabledTools == nil {
		return allTools
	}
	// filter out disabled tools (exclude mode)
	return filterSlice(allTools, disabledTools, false)
}

func resolveReadOnlyTools(tools []string) []string {
	readOnlyTools := []string{"glob", "grep", "ls", "sourcegraph", "view", "structural_search", "workspace_search", "git", "gh", "memory_search", "memory_read"}
	// filter to only include tools that are in allowedtools (include mode)
	return filterSlice(tools, readOnlyTools, true)
}

func filterSlice(data []string, mask []string, include bool) []string {
	var filtered []string
	for _, s := range data {
		// if include is true, we include items that ARE in the mask
		// if include is false, we include items that are NOT in the mask
		if include == slices.Contains(mask, s) {
			filtered = append(filtered, s)
		}
	}
	return filtered
}

func (c *Config) SetupAgents() {
	allowedTools := resolveAllowedTools(allToolNames(), c.Options.DisabledTools)

	agents := map[string]Agent{
		AgentSystem: {
			ID:           AgentSystem,
			Name:         "System",
			Description:  "An agent that helps with executing coding tasks.",
			Model:        SelectedModelTypeLarge,
			ContextPaths: c.Options.ContextPaths,
			AllowedTools: allowedTools,
		},

		AgentTask: {
			ID:           AgentTask,
			Name:         "Task",
			Description:  "An agent that helps with searching for context and finding implementation details.",
			Model:        SelectedModelTypeLarge,
			ContextPaths: c.Options.ContextPaths,
			AllowedTools: resolveReadOnlyTools(allowedTools),
			// NO MCPs or LSPs by default
			AllowedMCP: map[string][]string{},
		},
	}
	c.Agents = agents
}

func (c *ProviderConfig) TestConnection(resolver VariableResolver) error {
	var (
		providerID = catwalk.InferenceProvider(c.ID)
		testURL    = ""
		headers    = make(map[string]string)
		apiKey, _  = resolver.ResolveValue(c.APIKey)
	)

	switch providerID {
	case catwalk.InferenceProviderMiniMax, catwalk.InferenceProviderMiniMaxChina:
		// NOTE: MiniMax has no good endpoint we can use to validate the API key.
		return nil
	case catwalk.InferenceProviderAlibabaSingapore:
		// NOTE: Alibaba has no good endpoint we can use to validate the API key.
		// Let's at least check the pattern.
		if !strings.HasPrefix(apiKey, "sk-") {
			return fmt.Errorf("invalid API key format for provider %s", c.ID)
		}
		return nil
	}

	switch c.Type {
	case catwalk.TypeOpenAI, catwalk.TypeOpenAICompat, catwalk.TypeOpenRouter:
		baseURL, _ := resolver.ResolveValue(c.BaseURL)
		baseURL = cmp.Or(baseURL, "https://api.openai.com/v1")

		switch providerID {
		case catwalk.InferenceProviderOpenRouter:
			testURL = baseURL + "/credits"
		case catwalk.InferenceProviderOpenCodeGo:
			testURL = strings.Replace(baseURL, "/go", "", 1) + "/models"
		default:
			testURL = baseURL + "/models"
		}

		headers["Authorization"] = "Bearer " + apiKey
	case catwalk.TypeAnthropic:
		baseURL, _ := resolver.ResolveValue(c.BaseURL)
		baseURL = cmp.Or(baseURL, "https://api.anthropic.com/v1")

		switch providerID {
		case catwalk.InferenceKimiCoding:
			testURL = baseURL + "/v1/models"
		default:
			testURL = baseURL + "/models"
		}

		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
	case catwalk.TypeGoogle:
		baseURL, _ := resolver.ResolveValue(c.BaseURL)
		baseURL = cmp.Or(baseURL, "https://generativelanguage.googleapis.com")
		testURL = baseURL + "/v1beta/models?key=" + url.QueryEscape(apiKey)
	case catwalk.TypeBedrock:
		// NOTE: Bedrock has a `/foundation-models` endpoint that we could in
		// theory use, but apparently the authorization is region-specific,
		// so it's not so trivial.
		if strings.HasPrefix(apiKey, "ABSK") { // Bedrock API keys
			return nil
		}
		return errors.New("not a valid bedrock api key")
	case catwalk.TypeVercel:
		// NOTE: Vercel does not validate API keys on the `/models` endpoint.
		if strings.HasPrefix(apiKey, "vck_") { // Vercel API keys
			return nil
		}
		return errors.New("not a valid vercel api key")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := &http.Client{}
	req, err := http.NewRequestWithContext(ctx, "GET", testURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request for provider %s: %w", c.ID, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for k, v := range c.ExtraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to create request for provider %s: %w", c.ID, err)
	}
	defer resp.Body.Close()

	switch providerID {
	case catwalk.InferenceProviderZAI:
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("failed to connect to provider %s: %s", c.ID, resp.Status)
		}
	default:
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("failed to connect to provider %s: %s", c.ID, resp.Status)
		}
	}
	return nil
}

// resolveEnvs expands every value in envs through the given resolver
// and returns a fresh "KEY=value" slice sorted by key. The input map is
// not mutated. On the first resolution failure it returns nil and an
// error identifying the offending variable; the inner resolver error is
// already sanitized by ResolveValue and is wrapped with %w.
func resolveEnvs(envs map[string]string, r VariableResolver) ([]string, error) {
	if len(envs) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(envs))
	for k := range envs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	res := make([]string, 0, len(envs))
	for _, k := range keys {
		v, err := r.ResolveValue(envs[k])
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", k, err)
		}
		registerCredentialValue(k, v)
		res = append(res, fmt.Sprintf("%s=%s", k, v))
	}
	return res, nil
}

func ptrValOr[T any](t *T, el T) T {
	if t == nil {
		return el
	}
	return *t
}
