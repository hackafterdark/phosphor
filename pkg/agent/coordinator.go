package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/internal/discover"
	"github.com/hackafterdark/phosphor/internal/log"
	memorytools "github.com/hackafterdark/phosphor/internal/memory/tools"
	"github.com/hackafterdark/phosphor/internal/oauth/copilot"
	"github.com/hackafterdark/phosphor/internal/proto"
	"github.com/hackafterdark/phosphor/pkg/agent/notify"
	"github.com/hackafterdark/phosphor/pkg/agent/parser"
	"github.com/hackafterdark/phosphor/pkg/agent/prompt"
	"github.com/hackafterdark/phosphor/pkg/agent/tools"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/egress"
	"github.com/hackafterdark/phosphor/pkg/filetracker"
	"github.com/hackafterdark/phosphor/pkg/goal"
	"github.com/hackafterdark/phosphor/pkg/history"
	"github.com/hackafterdark/phosphor/pkg/hooks"
	"github.com/hackafterdark/phosphor/pkg/lsp"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/hackafterdark/phosphor/pkg/skills"
	"golang.org/x/sync/errgroup"

	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/azure"
	"charm.land/fantasy/providers/bedrock"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"
	"charm.land/fantasy/providers/vercel"
	openaisdk "github.com/charmbracelet/openai-go/option"
	"github.com/hackafterdark/phosphor/internal/jsonmerge"
)

// Coordinator errors.
var (
	errSystemAgentNotConfigured        = errors.New("system agent not configured")
	errModelProviderNotConfigured      = errors.New("model provider not configured")
	errLargeModelNotSelected           = errors.New("large model not selected")
	errSmallModelNotSelected           = errors.New("small model not selected")
	errLargeModelProviderNotConfigured = errors.New("large model provider not configured")
	errSmallModelProviderNotConfigured = errors.New("small model provider not configured")
	errLargeModelNotFound              = errors.New("large model not found in provider config")
	errSmallModelNotFound              = errors.New("small model not found in provider config")
)

// Copilot models that use the Responses API instead of Chat Completions.
var copilotResponsesModels = map[string]bool{
	"gpt-5.2":       true,
	"gpt-5.2-codex": true,
	"gpt-5.3-codex": true,
	"gpt-5.4":       true,
	"gpt-5.4-mini":  true,
	"gpt-5.5":       true,
	"gpt-5-mini":    true,
}

// OpenCode models that user Anthropic Messages API instead of Chat Completions.
var opencodeMessagesModels = map[string]bool{
	"qwen3.7-max": true,
}

// ProviderPolicy defines template and reasoning defaults passed to providers
// that support Jinja chat templates (e.g. vLLM, OpenRouter). The fields are
// exported so they can be extended or overridden via configuration in the
// future without changing the struct layout.
type ProviderPolicy struct {
	// ChatTemplateKwargs are injected into the request body under the
	// "chat_template_kwargs" key so that providers can forward them to
	// Jinja-based chat templates.
	ChatTemplateKwargs map[string]any
}

// defaultProviderPolicy returns a policy with safe defaults for thinking
// preservation and enabling. Callers may mutate the returned value or
// replace ChatTemplateKwargs before passing it to the request builder.
func defaultProviderPolicy() ProviderPolicy {
	return ProviderPolicy{
		ChatTemplateKwargs: map[string]any{
			"preserve_thinking": true,
			"enable_thinking":   true,
		},
	}
}

type Coordinator interface {
	// INFO: (kujtim) this is not used yet we will use this when we have multiple agents
	// SetMainAgent(string)
	Run(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error)
	// RunAccepted runs a call that was already accepted via
	// BeginAccepted on the fire-and-forget dispatch path. The handle is
	// the only carrier of accept-state across the backend.runAgent /
	// Coordinator / sessionAgent.Run layers: it reaches
	// sessionAgent.Run as SessionAgentCall.Accepted, where it is
	// consumed under dispatchMu once the accepted -> (cancel-on-entry |
	// queued | active) transition is chosen.
	RunAccepted(ctx context.Context, accept *AcceptedRun, sessionID, prompt string, msg *proto.AgentMessage, attachments ...message.Attachment) (*fantasy.AgentResult, error)
	BeginAccepted(sessionID string) *AcceptedRun
	Cancel(sessionID string)
	CancelAll()
	IsSessionBusy(sessionID string) bool
	IsBusy() bool
	QueuedPrompts(sessionID string) int
	QueuedPromptsList(sessionID string) []string
	ClearQueue(sessionID string)
	Summarize(context.Context, string) error
	Model() Model
	UpdateModels(ctx context.Context) error
	GoalRuntime() *goal.Runtime
	GenerateTitle(ctx context.Context, sessionID, prompt string)
}

type coordinator struct {
	cfg         *config.ConfigStore
	sessions    session.Service
	messages    message.Service
	permissions permission.Service
	history     history.Service
	filetracker filetracker.Service
	goalService goal.Service
	goalRuntime *goal.Runtime
	lspManager  *lsp.Manager
	notify      pubsub.Publisher[notify.Notification]
	runComplete pubsub.Publisher[notify.RunComplete]

	currentAgent SessionAgent
	agents       map[string]SessionAgent

	// redactionPolicy is the per-agent snapshot of the secret-protection
	// switches, frozen from this workspace's config at agent construction and
	// handed to the tool constructors and the wire mask. It is never process
	// state: in serve mode each workspace keeps its own snapshot, so a
	// later-built agent cannot clobber an earlier one's guards. It is built
	// exactly once per coordinator (redactionPolicyOnce) so asynchronous
	// rebuilds — UpdateModels, sub-agent construction — can never swap the
	// instance under tools that captured it at construction.
	redactionPolicy     *tools.Policy
	redactionPolicyOnce sync.Once

	// originPins persists the approved repository origin pin across git/gh
	// tool rebuilds for this workspace, so a rebuild cannot re-seed and
	// silently trust a changed origin without approval.
	originPins *tools.OriginPinStore

	// Skills discovery results (session-start snapshot).
	allSkills    []*skills.Skill // Pre-filter: all discovered after dedup.
	activeSkills []*skills.Skill // Post-filter: active skills only.
	skillTracker *skills.Tracker

	readyWg errgroup.Group

	prompt     *prompt.Prompt
	largeModel Model
	smallModel Model

	// tuiAllowPrompt is invoked when a host is not in any allow list.
	// The tool (e.g. web_fetch) calls it to display a TUI prompt: "WebFetch is
	// requesting access to [host]. Allow this domain?" and returns (allowed, nil)
	// or (denied, nil).
	tuiAllowPrompt func(ctx context.Context, host string) (bool, error)
}

func NewCoordinator(
	ctx context.Context,
	cfg *config.ConfigStore,
	sessions session.Service,
	messages message.Service,
	permissions permission.Service,
	history history.Service,
	filetracker filetracker.Service,
	goalService goal.Service,
	lspManager *lsp.Manager,
	notify pubsub.Publisher[notify.Notification],
	runComplete pubsub.Publisher[notify.RunComplete],
	skillsMgr *skills.Manager,
) (Coordinator, error) {
	// Skills are pre-discovered by the caller (see app.New /
	// backend.CreateWorkspace) and passed in via the manager. If no
	// manager was provided (legacy callers), fall back to an in-line
	// discovery so the coordinator still works.
	var allSkills, activeSkills []*skills.Skill
	if skillsMgr != nil {
		allSkills = skillsMgr.AllSkills()
		activeSkills = skillsMgr.ActiveSkills()
	} else {
		allSkills, activeSkills = discoverSkills(cfg)
	}
	skillTracker := skills.NewTracker(activeSkills)

	// Reload custom queries initially.
	if err := parser.ReloadQueries(cfg.WorkingDir()); err != nil {
		slog.Error("Failed to reload queries on startup", "error", err)
	}

	c := &coordinator{
		cfg:          cfg,
		sessions:     sessions,
		messages:     messages,
		permissions:  permissions,
		history:      history,
		filetracker:  filetracker,
		goalService:  goalService,
		lspManager:   lspManager,
		notify:       notify,
		runComplete:  runComplete,
		agents:       make(map[string]SessionAgent),
		allSkills:    allSkills,
		activeSkills: activeSkills,
		skillTracker: skillTracker,
		originPins:   tools.NewOriginPinStore(),
	}
	c.goalRuntime = goal.NewRuntime(goalService, c, notify, func() int {
		if a := cfg.Config().Options.Agent; a != nil {
			return a.MaxContinuations
		}
		return 0
	}, func() goal.RuntimeLimits {
		var a config.AgentConfig
		if opts := cfg.Config().Options.Agent; opts != nil {
			a = *opts
		}
		return goal.RuntimeLimits{
			WatchdogInterval:     time.Duration(a.GoalWatchdogIntervalSeconds) * time.Second,
			MaxConsecutiveErrors: a.MaxConsecutiveErrors,
		}
	})

	// Wire the TUI allow-prompt callback. The tool (e.g. web_fetch) invokes
	// this when a host is not in any allow list; the TUI shows
	// "WebFetch is requesting access to [host]. Allow this domain?" and the
	// user responds allow/deny. The result is written to the in-memory allow
	// list so we don't re-prompt on the next request.
	c.tuiAllowPrompt = func(ctx context.Context, host string) (bool, error) {
		if c.permissions.SkipRequests() {
			return true, nil
		}
		sessionID := tools.GetSessionFromContext(ctx)
		granted, err := c.permissions.Request(ctx, permission.CreatePermissionRequest{
			SessionID:  sessionID,
			ToolName:   "web_fetch",
			ToolCallID: fmt.Sprintf("tui:allow:%s", host),
			Params:     fmt.Sprintf("WebFetch is requesting access to %s. Allow this domain?", host),
		})
		if err != nil {
			return false, fmt.Errorf("web_fetch TUI allow prompt failed: %w", err)
		}
		return granted, nil
	}

	agentCfg, ok := cfg.Config().Agents[config.AgentSystem]
	if !ok {
		return nil, errSystemAgentNotConfigured
	}

	prompt, err := systemPrompt(
		prompt.WithWorkingDir(c.cfg.WorkingDir()),
	)
	if err != nil {
		return nil, err
	}

	agent, err := c.buildAgent(ctx, prompt, agentCfg, false)
	if err != nil {
		return nil, err
	}
	c.currentAgent = agent
	c.agents[config.AgentSystem] = agent

	// Start watcher for custom queries directory.
	if err := parser.StartWatcher(cfg.WorkingDir(), func() {
		c.reloadQueriesAndPrompt(context.Background())
	}); err != nil {
		slog.Warn("Failed to start custom queries file watcher", "error", err)
	}

	return c, nil
}

func (c *coordinator) Run(ctx context.Context, sessionID string, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	return c.run(ctx, nil, sessionID, prompt, nil, attachments...)
}

// RunAccepted implements Coordinator. When msg is non-nil, sampling parameters
// from it override model config defaults (used by the OpenAI-compatible API).
func (c *coordinator) RunAccepted(ctx context.Context, accept *AcceptedRun, sessionID string, prompt string, msg *proto.AgentMessage, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	return c.run(ctx, accept, sessionID, prompt, msg, attachments...)
}

// run is the shared implementation behind Run and RunAccepted. When
// accept is non-nil it is threaded onto the SessionAgentCall as
// Accepted so sessionAgent.Run can consume the accept reservation under
// dispatchMu; when nil (the in-process/local path) no accept tracking
// applies. When msg is non-nil, sampling parameters are taken from it
// instead of the model config (used by the OpenAI-compatible API).
func (c *coordinator) run(ctx context.Context, accept *AcceptedRun, sessionID string, prompt string, msg *proto.AgentMessage, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	if err := c.readyWg.Wait(); err != nil {
		return nil, err
	}

	// refresh models before each run
	if err := c.UpdateModels(ctx); err != nil {
		return nil, fmt.Errorf("failed to update models: %w", err)
	}

	model := c.currentAgent.Model()
	maxTokens := model.CatwalkCfg.DefaultMaxTokens
	if model.ModelCfg.MaxTokens != 0 {
		maxTokens = model.ModelCfg.MaxTokens
	}

	if !model.CatwalkCfg.SupportsImages && attachments != nil {
		// The active model cannot accept image/file attachments, so keep
		// only the ones that can be inlined as text (text/* plus
		// text-like formats such as application/json). Log and notify
		// whenever something is dropped so the user is not left wondering
		// why their image vanished.
		var dropped []string
		filteredAttachments := make([]message.Attachment, 0, len(attachments))
		for _, att := range attachments {
			if att.IsTextLike() {
				filteredAttachments = append(filteredAttachments, att)
				continue
			}
			label := att.FileName
			if label == "" {
				label = att.FilePath
			}
			if label == "" {
				label = "attachment"
			}
			if att.MimeType != "" {
				label = label + " (" + att.MimeType + ")"
			}
			dropped = append(dropped, label)
		}
		if len(dropped) > 0 {
			slog.Warn("Attachments stripped: model does not support images",
				"model", model.CatwalkCfg.Name,
				"dropped", strings.Join(dropped, ", "),
			)
			c.publishAttachmentStripped(sessionID, model.CatwalkCfg.Name, dropped)
		}
		attachments = filteredAttachments
	}

	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return nil, errModelProviderNotConfigured
	}

	mergedOptions, temp, topP, topK, freqPenalty, presPenalty := mergeCallOptions(model, providerCfg)

	// Apply sampling parameter overrides from the client (e.g. OpenAI-compatible API).
	// When msg is non-nil, its sampling values take precedence over model config defaults.
	if msg != nil {
		if msg.Temperature != nil {
			temp = msg.Temperature
		}
		if msg.MaxOutputTokens > 0 {
			maxTokens = msg.MaxOutputTokens
		}
		if msg.TopP != nil {
			topP = msg.TopP
		}
		if msg.TopK != nil {
			topK = msg.TopK
		}
		if msg.FrequencyPenalty != nil {
			freqPenalty = msg.FrequencyPenalty
		}
		if msg.PresencePenalty != nil {
			presPenalty = msg.PresencePenalty
		}
		if msg.Seed != nil {
			model.ModelCfg.Seed = msg.Seed
		}
		if msg.MinP != nil {
			model.ModelCfg.MinP = msg.MinP
		}
		if msg.RepetitionPenalty != nil {
			model.ModelCfg.RepetitionPenalty = msg.RepetitionPenalty
		}
		if len(msg.Stop) > 0 {
			model.ModelCfg.Stop = msg.Stop
		}
		if msg.TopLogProbs != nil {
			model.ModelCfg.TopLogProbs = msg.TopLogProbs
		}
		if msg.MaxThinkingTokens != nil && *msg.MaxThinkingTokens > 0 {
			model.ModelCfg.MaxThinkingTokens = msg.MaxThinkingTokens
		}
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		// NOTE(@andreynering): We don't return here because the event handling to ask the user to reauthenticate
		// depends on the flow below. If refresh fails, proceed with the token we have.
		slog.Error("Failed to refresh OAuth2 token. Proceeding with existing token.", "error", err)
	}

	// Coalesce per-attempt RunComplete payloads so only the final
	// outcome reaches subscribers. Without this, the first attempt's
	// failed RunComplete (unauthorized) would race ahead of the
	// retry's success, and `phosphor run` would exit on the stale error
	// before ever seeing the retry result. Each attempt's
	// SessionAgentCall.OnComplete hook overwrites latest; we publish
	// exactly once after retries resolve, via PublishMustDeliver, so
	// a momentarily-full subscriber buffer can't silently drop the
	// terminal event.
	var (
		latest    notify.RunComplete
		hasLatest bool
	)
	onComplete := func(rc notify.RunComplete) {
		latest = rc
		hasLatest = true
	}
	// Propagate the caller-supplied RunID (set via agent.WithRunID
	// at the HTTP boundary in backend.SendMessage) onto the
	// SessionAgentCall so the terminal RunComplete event echoes it
	// back. Both attempts in the retry chain reuse the same RunID;
	// the coalesce closure publishes the final outcome under that
	// same correlator.
	runID := RunIDFromContext(ctx)

	// Check if this session is stateless (agent should skip history loading).
	isStateless, _ := c.isSessionStateless(ctx, sessionID)

	run := func() (*fantasy.AgentResult, error) {
		call := SessionAgentCall{
			SessionID:         sessionID,
			RunID:             runID,
			Prompt:            prompt,
			IsStateless:       isStateless,
			Attachments:       attachments,
			MaxOutputTokens:   maxTokens,
			ProviderOptions:   mergedOptions,
			Temperature:       temp,
			TopP:              topP,
			TopK:              topK,
			FrequencyPenalty:  freqPenalty,
			PresencePenalty:   presPenalty,
			Seed:              model.ModelCfg.Seed,
			MinP:              model.ModelCfg.MinP,
			RepetitionPenalty: model.ModelCfg.RepetitionPenalty,
			Stop:              model.ModelCfg.Stop,
			TopLogProbs:       model.ModelCfg.TopLogProbs,
			MaxThinkingTokens: model.ModelCfg.MaxThinkingTokens,
			OnComplete:        onComplete,
			Accepted:          accept,
		}
		// Use msg.UserPrompt for persistence if available (OpenAI API path),
		// otherwise fall back to the stitched prompt.
		if msg != nil && msg.UserPrompt != "" {
			call.UserPrompt = msg.UserPrompt
		} else {
			call.UserPrompt = prompt
		}
		return c.currentAgent.Run(ctx, call)
	}
	beforeLoaded := c.skillTracker.LoadedNames()
	var result *fantasy.AgentResult
	originalErr := c.runWithUnauthorizedRetry(ctx, providerCfg, func() error {
		var err error
		result, err = run()
		return err
	})
	logTurnSkillUsage(sessionID, prompt, c.activeSkills, c.skillTracker, beforeLoaded)

	if c.isBadRequest(originalErr) {
		// Retry once on Bad Request — vLLM's tool call parser can produce
		// malformed output that triggers context overflow. The model often
		// produces valid output on the second attempt.
		slog.Warn("Bad Request from provider, retrying once", "error", originalErr, "session_id", sessionID)
		result, originalErr = run()
		if c.isBadRequest(originalErr) {
			// Second fallback: the sanitized tool call input is still
			// malformed (e.g. unquoted keys, trailing commas). Before
			// stripping the last tool call, inject a Tool Observation
			// so the model understands why the call failed and can
			// self-correct on the next attempt.
			// Use a fresh background context so a user-initiated cancel
			// (Escape key) does not cause this attempt to fail instantly.
			slog.Warn("Bad Request persists after first retry, stripping last tool call and retrying", "error", originalErr, "session_id", sessionID)
			stripCtx := WithStripLastToolCall(context.Background())
			// Inject the tool observation error into the session so the
			// agent can see why the call failed and self-correct.
			c.injectToolObservation(stripCtx, sessionID, originalErr)
			result, originalErr = c.currentAgent.Run(stripCtx, SessionAgentCall{
				SessionID:        sessionID,
				RunID:            runID,
				Prompt:           prompt,
				Attachments:      attachments,
				MaxOutputTokens:  maxTokens,
				ProviderOptions:  mergedOptions,
				Temperature:      temp,
				TopP:             topP,
				TopK:             topK,
				FrequencyPenalty: freqPenalty,
				PresencePenalty:  presPenalty,
				OnComplete:       onComplete,
			})
			// If the third attempt also fails with 400, do NOT retry
			// further. The error is permanent (e.g. model
			// misconfiguration, invalid parameters) and retrying would
			// only create an infinite loop.
			if c.isBadRequest(originalErr) {
				slog.Error("Bad Request recovery failed after 3 attempts; not retrying further", "error", originalErr, "session_id", sessionID)
			}
		}
	}

	if originalErr == nil {
		if c.goalRuntime != nil {
			go func() {
				c.goalRuntime.OnTurnFinished(context.Background(), sessionID)
			}()
		}
	} else if c.goalRuntime != nil {
		// The goal runtime classifies the failure and decides: transient
		// errors get a backed-off automatic continuation, permanent ones
		// and cancellations pause the goal with an explanation. Without
		// this an errored turn silently strands an active goal until a
		// human notices and runs /goal resume.
		c.goalRuntime.OnTurnError(context.Background(), sessionID, originalErr)
	}

	if hasLatest && c.runComplete != nil {
		c.runComplete.PublishMustDeliver(ctx, pubsub.UpdatedEvent, latest)
		// Signal to the dispatcher (backend.runAgent) that the
		// authoritative terminal RunComplete for this run was already
		// emitted, so it does not publish a duplicate fallback for the
		// error it is about to receive.
		MarkRunCompletePublished(ctx)
	}
	return result, originalErr
}

// publishAttachmentStripped emits a notification so TUI and API clients can
// surface dropped attachments to the user instead of failing silently.
func (c *coordinator) publishAttachmentStripped(sessionID, modelName string, dropped []string) {
	if c.notify == nil {
		return
	}
	c.notify.Publish(pubsub.CreatedEvent, notify.Notification{
		SessionID: sessionID,
		Type:      notify.TypeAttachmentStripped,
		Message: fmt.Sprintf("Model %s does not support image attachments. %d file(s) were not sent: %s",
			modelName, len(dropped), strings.Join(dropped, ", ")),
	})
}

func getProviderOptions(model Model, providerCfg config.ProviderConfig) fantasy.ProviderOptions {
	options := fantasy.ProviderOptions{}

	cfgOpts := []byte("{}")
	providerCfgOpts := []byte("{}")
	catwalkOpts := []byte("{}")

	if model.ModelCfg.ProviderOptions != nil {
		data, err := json.Marshal(model.ModelCfg.ProviderOptions)
		if err == nil {
			cfgOpts = data
		}
	}

	if providerCfg.ProviderOptions != nil {
		data, err := json.Marshal(providerCfg.ProviderOptions)
		if err == nil {
			providerCfgOpts = data
		}
	}

	if model.CatwalkCfg.Options.ProviderOptions != nil {
		data, err := json.Marshal(model.CatwalkCfg.Options.ProviderOptions)
		if err == nil {
			catwalkOpts = data
		}
	}

	mergedJSON, err := jsonmerge.Merge(catwalkOpts, providerCfgOpts, cfgOpts)
	if err != nil {
		slog.Error("Could not merge call config", "err", err, "catwalk_opts", string(catwalkOpts), "provider_opts", string(providerCfgOpts), "model_opts", string(cfgOpts))
		return options
	}

	var mergedOptions map[string]any
	if err := json.Unmarshal(mergedJSON, &mergedOptions); err != nil {
		slog.Error("Could not unmarshal merged config", "err", err)
		return options
	}

	shouldSetEffort := model.CatwalkCfg.CanReason &&
		slices.Contains(model.CatwalkCfg.ReasoningLevels, model.ModelCfg.ReasoningEffort)

	// Inject per-model sampling parameters into mergedOptions before the
	// provider-specific switch. Each case below maps them to the field
	// names that its provider's Fantasy parser expects.
	if model.ModelCfg.Seed != nil {
		mergedOptions["seed"] = *model.ModelCfg.Seed
	}
	if model.ModelCfg.MinP != nil {
		mergedOptions["min_p"] = *model.ModelCfg.MinP
	}
	if model.ModelCfg.RepetitionPenalty != nil {
		mergedOptions["repetition_penalty"] = *model.ModelCfg.RepetitionPenalty
	}
	if len(model.ModelCfg.Stop) > 0 {
		mergedOptions["stop"] = model.ModelCfg.Stop
	}
	if model.ModelCfg.TopLogProbs != nil {
		mergedOptions["top_logprobs"] = *model.ModelCfg.TopLogProbs
	}

	switch providerCfg.Type {
	case openai.Name, azure.Name:
		_, hasReasoningEffort := mergedOptions["reasoning_effort"]
		if !hasReasoningEffort && shouldSetEffort {
			mergedOptions["reasoning_effort"] = model.ModelCfg.ReasoningEffort
		}
		if openai.IsResponsesModel(model.CatwalkCfg.ID) {
			if openai.IsResponsesReasoningModel(model.CatwalkCfg.ID) {
				mergedOptions["reasoning_summary"] = "auto"
				mergedOptions["include"] = []openai.IncludeType{openai.IncludeReasoningEncryptedContent}
			}
			parsed, err := openai.ParseResponsesOptions(mergedOptions)
			if err == nil {
				options[openai.Name] = parsed
			}
		} else {
			parsed, err := openai.ParseOptions(mergedOptions)
			if err == nil {
				options[openai.Name] = parsed
			}
		}
	case anthropic.Name, bedrock.Name:
		var (
			_, hasEffort = mergedOptions["effort"]
			_, hasThink  = mergedOptions["thinking"]
			extraBody    = make(map[string]any)
		)

		switch providerCfg.ID {
		case string(catwalk.InferenceProviderAlibabaSingapore):
			switch {
			case !hasEffort && shouldSetEffort:
				extraBody["reasoning_effort"] = model.ModelCfg.ReasoningEffort
			case !hasThink && model.CatwalkCfg.CanReason:
				if model.ModelCfg.Think {
					extraBody["thinking"] = map[string]any{"type": "enabled"}
				} else {
					extraBody["thinking"] = map[string]any{"type": "disabled"}
				}
			}
			mergedOptions["extra_body"] = extraBody

		default:
			switch {
			case !hasEffort && shouldSetEffort:
				mergedOptions["effort"] = model.ModelCfg.ReasoningEffort
			case !hasThink && model.ModelCfg.Think:
				mergedOptions["thinking"] = map[string]any{"budget_tokens": 2000}
			}
		}

		// Inject max_thinking_tokens as thinking.budget_tokens when not
		// already set by user config or effort defaults.
		if model.ModelCfg.MaxThinkingTokens != nil {
			if _, hasThink := mergedOptions["thinking"]; !hasThink {
				mergedOptions["thinking"] = map[string]any{
					"budget_tokens": *model.ModelCfg.MaxThinkingTokens,
				}
			} else if thinkMap, ok := mergedOptions["thinking"].(map[string]any); ok {
				if _, hasBudget := thinkMap["budget_tokens"]; !hasBudget {
					thinkMap["budget_tokens"] = *model.ModelCfg.MaxThinkingTokens
				}
			}
		}

		parsed, err := anthropic.ParseOptions(mergedOptions)
		if err == nil {
			options[anthropic.Name] = parsed
		}

	case openrouter.Name:
		_, hasReasoning := mergedOptions["reasoning"]
		if !hasReasoning && shouldSetEffort {
			mergedOptions["reasoning"] = map[string]any{
				"enabled": true,
				"effort":  model.ModelCfg.ReasoningEffort,
			}
		}
		// Inject max_thinking_tokens as reasoning.max_tokens.
		if model.ModelCfg.MaxThinkingTokens != nil {
			if _, hasReasoning := mergedOptions["reasoning"]; !hasReasoning {
				mergedOptions["reasoning"] = map[string]any{
					"max_tokens": *model.ModelCfg.MaxThinkingTokens,
				}
			} else if reasonMap, ok := mergedOptions["reasoning"].(map[string]any); ok {
				if _, hasMax := reasonMap["max_tokens"]; !hasMax {
					reasonMap["max_tokens"] = *model.ModelCfg.MaxThinkingTokens
				}
			}
		}
		parsed, err := openrouter.ParseOptions(mergedOptions)
		if err == nil {
			options[openrouter.Name] = parsed
		}
	case vercel.Name:
		_, hasReasoning := mergedOptions["reasoning"]
		if !hasReasoning && shouldSetEffort {
			mergedOptions["reasoning"] = map[string]any{
				"enabled": true,
				"effort":  model.ModelCfg.ReasoningEffort,
			}
		}
		// Inject max_thinking_tokens as reasoning.max_tokens.
		if model.ModelCfg.MaxThinkingTokens != nil {
			if _, hasReasoning := mergedOptions["reasoning"]; !hasReasoning {
				mergedOptions["reasoning"] = map[string]any{
					"max_tokens": *model.ModelCfg.MaxThinkingTokens,
				}
			} else if reasonMap, ok := mergedOptions["reasoning"].(map[string]any); ok {
				if _, hasMax := reasonMap["max_tokens"]; !hasMax {
					reasonMap["max_tokens"] = *model.ModelCfg.MaxThinkingTokens
				}
			}
		}
		parsed, err := vercel.ParseOptions(mergedOptions)
		if err == nil {
			options[vercel.Name] = parsed
		}
	case google.Name:
		_, hasReasoning := mergedOptions["thinking_config"]
		if !hasReasoning {
			if strings.HasPrefix(model.CatwalkCfg.ID, "gemini-2") {
				mergedOptions["thinking_config"] = map[string]any{
					"thinking_budget":  2000,
					"include_thoughts": true,
				}
			} else {
				mergedOptions["thinking_config"] = map[string]any{
					"thinking_level":   model.ModelCfg.ReasoningEffort,
					"include_thoughts": true,
				}
			}
		}
		// Inject max_thinking_tokens as thinking_config.thinking_budget.
		if model.ModelCfg.MaxThinkingTokens != nil {
			if tcMap, ok := mergedOptions["thinking_config"].(map[string]any); ok {
				if _, hasBudget := tcMap["thinking_budget"]; !hasBudget {
					tcMap["thinking_budget"] = *model.ModelCfg.MaxThinkingTokens
				}
			}
		}
		parsed, err := google.ParseOptions(mergedOptions)
		if err == nil {
			options[google.Name] = parsed
		}
	case openaicompat.Name:
		extraBody := make(map[string]any)

		// Inject chat_template_kwargs so Jinja-based providers can
		// preserve and enable thinking tags in the model output.
		policy := defaultProviderPolicy()
		extraBody["chat_template_kwargs"] = policy.ChatTemplateKwargs

		// An explicit user choice overrides the policy's enable_thinking
		// kwarg default. io.net manages thinking through its own fields.
		if providerCfg.Type == openaicompat.Name &&
			providerCfg.ID != string(catwalk.InferenceProviderIoNet) &&
			model.ModelCfg.EnableThinking != "" {
			if kwargs, ok := extraBody["chat_template_kwargs"].(map[string]any); ok {
				kwargs["enable_thinking"] = model.ModelCfg.EnableThinking == "on"
			}
		}

		// Uncataloged models on plain openai-compat providers (local
		// vLLM, SGLang, llama.cpp, ...) have no declared reasoning
		// levels, so the catalog gate above would discard a user-set
		// effort. Engines that don't support reasoning_effort ignore the
		// field, so pass it through when the catalog declares no levels.
		compatEffortPassThrough := providerCfg.Type == openaicompat.Name &&
			providerCfg.ID != string(catwalk.InferenceProviderIoNet) &&
			len(model.CatwalkCfg.ReasoningLevels) == 0 &&
			model.ModelCfg.ReasoningEffort != ""

		_, hasReasoningEffort := mergedOptions["reasoning_effort"]
		if !hasReasoningEffort && (shouldSetEffort || compatEffortPassThrough) {
			switch providerCfg.ID {
			case string(catwalk.InferenceProviderIoNet):
				extraBody["reasoning"] = map[string]string{"effort": model.ModelCfg.ReasoningEffort}
			default:
				mergedOptions["reasoning_effort"] = model.ModelCfg.ReasoningEffort
				// Jinja-based engines (llama.cpp, vLLM, ...) consume
				// reasoning_effort as a chat template kwarg (e.g. the
				// Qwen3 template). Inject it there as well.
				if kwargs, ok := extraBody["chat_template_kwargs"].(map[string]any); ok {
					if _, hasKwarg := kwargs["reasoning_effort"]; !hasKwarg {
						kwargs["reasoning_effort"] = model.ModelCfg.ReasoningEffort
					}
				}
			}
		}

		// "reasoning effort" is a standard OpenAI field, but "thinking" is not.
		// Setting it in the right way for each provider.
		// TODO: Abstract this in Fantasy somehow?
		// TODO: Allow custom providers to specify how to set this?
		switch providerCfg.ID {
		case string(catwalk.InferenceProviderIoNet):
			if _, ok := extraBody["reasoning"]; !ok && model.CatwalkCfg.CanReason {
				if model.ModelCfg.Think {
					extraBody["reasoning"] = map[string]string{"effort": "medium"}
				} else {
					extraBody["reasoning"] = map[string]string{"effort": "none"}
				}
			}
		case string(catwalk.InferenceProviderZAI), string(catwalk.InferenceProviderDeepSeek):
			if model.ModelCfg.Think || model.ModelCfg.ReasoningEffort != "" {
				extraBody["thinking"] = map[string]any{
					"type": "enabled",
				}
			} else {
				extraBody["thinking"] = map[string]any{
					"type": "disabled",
				}
			}
		case string(catwalk.InferenceProviderFireworks):
			// NOTE: Fireworks break if we set both `reasoning_effort` and `thinking`.
			if model.ModelCfg.ReasoningEffort == "" {
				if model.ModelCfg.Think {
					extraBody["thinking"] = map[string]any{"type": "enabled"}
				} else {
					extraBody["thinking"] = map[string]any{"type": "disabled"}
				}
			}
		case string(catwalk.InferenceProviderAlibabaSingapore):
			if model.CatwalkCfg.CanReason {
				extraBody["enable_thinking"] = model.ModelCfg.Think
			}
		}

		// Inject max_thinking_tokens as extra_body.thinking.max_tokens
		// for openai-compat providers (vLLM, llama.cpp, etc.) that use
		// this field name for thinking/reasoning token budgets.
		if model.ModelCfg.MaxThinkingTokens != nil {
			if thinkMap, ok := extraBody["thinking"].(map[string]any); ok {
				if _, hasMax := thinkMap["max_tokens"]; !hasMax {
					thinkMap["max_tokens"] = *model.ModelCfg.MaxThinkingTokens
				}
			} else {
				extraBody["thinking"] = map[string]any{
					"max_tokens": *model.ModelCfg.MaxThinkingTokens,
				}
			}
		}

		// Route stop sequences through extraBody so they reach the inference
		// server. openaicompat.ProviderOptions has no Stop field, so any
		// value in mergedOptions["stop"] is silently dropped by ParseOptions.
		// mergedOptions["stop"] already holds the highest-priority value
		// (set at line ~570 from model.ModelCfg.Stop, overriding any
		// catwalk/provider-level defaults). Injecting here lets users
		// configure stop: ["<|im_end|>"] under models.large in phosphor.json
		// to override vLLM's default ChatML stop tokens (which include
		// <|im_start|>, causing generation to cut off prematurely).
		if stopVal, ok := mergedOptions["stop"]; ok {
			extraBody["stop"] = stopVal
		}

		// Ask vLLM to include the matched stop string in the returned content
		// instead of silently swallowing it (its default). Without this, a
		// step the engine truncates mid-generation by sampling the real
		// ChatML end-of-turn token (see coordinator comment above and
		// pkg/security/externalcontent/tokens.go) looks byte-for-byte
		// identical to a normal completion: the response just ends, with no
		// trace of what cut it off. With it, the token reaches Phosphor's
		// existing defang pipeline (pkg/agent/sanitization.go), which both
		// neutralizes it before storage and flags the step for the
		// forced-stop continuation in sessionAgent.Run. A user-supplied value
		// under models.large.options is left untouched.
		if _, ok := extraBody["include_stop_str_in_output"]; !ok {
			extraBody["include_stop_str_in_output"] = true
		}

		mergedOptions["extra_body"] = extraBody

		parsed, err := openaicompat.ParseOptions(mergedOptions)
		if err == nil {
			options[openaicompat.Name] = parsed
		}
	default:
		// Known custom providers (litellm, ollama, omlx) are
		// openai-compat under the hood.
		if discover.IsKnownCustomProvider(string(providerCfg.Type)) {
			parsed, err := openaicompat.ParseOptions(mergedOptions)
			if err == nil {
				options[openaicompat.Name] = parsed
			}
		}
	}

	return options
}

func mergeCallOptions(model Model, cfg config.ProviderConfig) (fantasy.ProviderOptions, *float64, *float64, *int64, *float64, *float64) {
	modelOptions := getProviderOptions(model, cfg)
	temp := cmp.Or(model.ModelCfg.Temperature, model.CatwalkCfg.Options.Temperature)
	topP := cmp.Or(model.ModelCfg.TopP, model.CatwalkCfg.Options.TopP)
	topK := cmp.Or(model.ModelCfg.TopK, model.CatwalkCfg.Options.TopK)
	freqPenalty := cmp.Or(model.ModelCfg.FrequencyPenalty, model.CatwalkCfg.Options.FrequencyPenalty)
	presPenalty := cmp.Or(model.ModelCfg.PresencePenalty, model.CatwalkCfg.Options.PresencePenalty)
	return modelOptions, temp, topP, topK, freqPenalty, presPenalty
}

func (c *coordinator) buildAgent(ctx context.Context, prompt *prompt.Prompt, agent config.Agent, isSubAgent bool) (SessionAgent, error) {
	large, small, err := c.buildAgentModels(ctx, isSubAgent)
	if err != nil {
		return nil, err
	}

	if !isSubAgent {
		c.prompt = prompt
		c.largeModel = large
	}

	largeProviderCfg, _ := c.cfg.Config().Providers.Get(large.ModelCfg.Provider)
	var (
		reflectionEnabled      bool
		maxReflectionTurns     int
		maxTokensContinuations int
	)
	if c.cfg.ActiveProfile() == "fiduciary" {
		reflectionEnabled = true
	} else if c.cfg.Config().Options.Agent != nil {
		reflectionEnabled = c.cfg.Config().Options.Agent.EnableReflection
	}
	if c.cfg.Config().Options.Agent != nil {
		maxReflectionTurns = c.cfg.Config().Options.Agent.MaxTurns
		maxTokensContinuations = c.cfg.Config().Options.Agent.MaxTokensContinuations
	}

	sec := c.cfg.Config().Security
	redactOutgoingSecrets := true
	redactOutgoingPII := false
	wireSecretsForced := c.cfg.Config().ShouldForceWireSecretRedaction()
	if sec != nil {
		if sec.RedactOutgoingSecrets != nil {
			redactOutgoingSecrets = *sec.RedactOutgoingSecrets
		}
		if sec.RedactOutgoingPII != nil {
			redactOutgoingPII = *sec.RedactOutgoingPII
		}
	}
	// Freeze the snapshot once per coordinator: the same instance is handed
	// to the tools and the wire mask of every agent built here, so tools and
	// mask can never end up on different policies or token stores.
	c.redactionPolicyOnce.Do(func() {
		c.redactionPolicy = c.redactionPolicyFromConfig()
	})
	redactionPolicy := c.redactionPolicy
	egressOn := c.cfg.Config().ShouldEnableEgressIsolation()
	// Arm the credential-isolation tier once, here at the same frozen snapshot
	// boundary. Start binds the loopback broker under the operator's net-policy
	// and latches whether subprocesses are routed through it. Only after the
	// broker is accepting do we enable the store, so an explicit opt-in that
	// cannot start fails closed instead of minting sentinels nobody can resolve.
	// Both operations are idempotent and frozen-at-startup, so a repeated build
	// or a model update that rebuilds the tools neither re-arms nor disarms the
	// tier mid-session.
	if egressOn {
		policy := egress.Policy{
			Enabled:        true,
			HTTPSOnly:      c.cfg.Config().ShouldEgressHTTPSONly(),
			AllowedHosts:   c.cfg.Config().EffectiveEgressAllowedHosts(),
			DeniedHosts:    c.cfg.Config().EffectiveEgressDeniedHosts(),
			DefaultPolicy:  c.cfg.Config().EgressDefaultPolicy(),
			DenyPrivateIPs: c.cfg.Config().ShouldDenyEgressPrivateIPs(),
			MaxBodyBytes:   c.cfg.Config().EgressMaxBodyBytes(),
		}
		if err := egress.Start(policy, c.cfg.Config().ShouldRouteEgressSubprocesses()); err != nil {
			return nil, fmt.Errorf("egress isolation is enabled but the broker failed to start: %w", err)
		}
		egress.SetEnabled(true)
	}

	result := NewSessionAgent(SessionAgentOptions{
		LargeModel:               large,
		SmallModel:               small,
		SystemPromptPrefix:       largeProviderCfg.SystemPromptPrefix,
		SystemPrompt:             "",
		IsSubAgent:               isSubAgent,
		DisableAutoSummarize:     c.cfg.Config().Options.DisableAutoSummarize,
		AutoContinueAfterSummary: c.cfg.Config().Options.AutoContinueAfterSummary,
		SummarizeThreshold:       c.cfg.Config().Options.SummarizeThreshold,
		MicroCompactionThreshold: func() float64 {
			if mc := c.cfg.Config().Options.Agent.MicroCompaction; mc != nil && mc.EnabledOrDefault() {
				return mc.Threshold
			}
			return 0
		}(),
		MicroCompactionRetentionTurns: func() int {
			if mc := c.cfg.Config().Options.Agent.MicroCompaction; mc != nil {
				return mc.RetentionTurns
			}
			return 0
		}(),
		IsYolo:                 c.permissions.SkipRequests(),
		Sessions:               c.sessions,
		Messages:               c.messages,
		GoalService:            c.goalService,
		Tools:                  nil,
		Notify:                 c.notify,
		RunComplete:            c.runComplete,
		ReflectionEnabled:      reflectionEnabled,
		MaxReflectionTurns:     maxReflectionTurns,
		MaxTokensContinuations: maxTokensContinuations,
		RedactOutgoingSecrets:  redactOutgoingSecrets,
		RedactOutgoingPII:      redactOutgoingPII,
		WireSecretsForced:      wireSecretsForced,
		RedactionPolicy:        redactionPolicy,
		WorkingDir:             c.cfg.WorkingDir(),
		PostTurnHooks:          c.cfg.Config().Hooks[hooks.EventStop],
		SessionEndHooks:        c.cfg.Config().Hooks[hooks.EventSessionEnd],
		MemoryEnabled:          memorytools.Enabled(c.cfg),
		MemoryDistill:          memorytools.DistillEnabled(c.cfg),
		MemoryRateFloorPct:     memorytools.Policy(c.cfg).RateLimitFloorPct,
		Permissions:            c.permissions,
		Config:                 c.cfg,
	})

	c.readyWg.Go(func() error {
		systemPrompt, err := c.rebuildSystemPrompt(ctx, prompt, large, isSubAgent)
		if err != nil {
			return err
		}
		result.SetSystemPrompt(systemPrompt)
		return nil
	})

	c.readyWg.Go(func() error {
		tools, err := c.buildTools(ctx, agent, isSubAgent, result.AddTool)
		if err != nil {
			return err
		}
		result.SetTools(tools)
		return nil
	})

	return result, nil
}

// redactionPolicyFromConfig freezes this workspace's secret-protection switches
// into an immutable per-agent snapshot. Every guard on the read/write/wire path
// derives from this one snapshot so that no later agent build — in serve mode
// several workspaces run concurrently — can alter this agent's guards, and no
// mid-session config or environment mutation can flip them off.
func (c *coordinator) redactionPolicyFromConfig() *tools.Policy {
	sec := c.cfg.Config().Security
	redactSensitiveFiles := true
	var sensitiveFilePatterns []string
	if sec != nil {
		if sec.RedactSensitiveFiles != nil {
			redactSensitiveFiles = *sec.RedactSensitiveFiles
		}
		sensitiveFilePatterns = sec.SensitiveFilePatterns
	}
	codeFileFP := c.cfg.Config().ShouldCodeFileFalsePositiveMode()
	tokenize := c.cfg.Config().ShouldTokenizeSecrets()
	jsonKeys := c.cfg.Config().ShouldRedactJSONKeys()
	learnedMem := c.cfg.Config().ShouldLearnedSecretMemory()
	// The sealed-sentinel read path is the opt-in egress-isolation tier. It arms
	// only when the operator both enabled the tier and asked to seal detected
	// secrets; otherwise the read path keeps emitting the plain non-reusable
	// sentinel and shipped output is unchanged.
	egressOn := c.cfg.Config().ShouldEnableEgressIsolation()
	sealSentinels := egressOn && c.cfg.Config().ShouldSealDetectedSecrets()
	return tools.NewPolicy(tools.RedactionPolicyOptions{
		CodeFileFPEnabled:          &codeFileFP,
		TokenizationEnabled:        &tokenize,
		JSONKeyRedactionEnabled:    &jsonKeys,
		ExtraJSONSecretKeys:        c.cfg.Config().EffectiveJSONSecretKeys(),
		LearnedSecretMemoryEnabled: &learnedMem,
		SealSentinelsEnabled:       &sealSentinels,
		SensitiveFilesEnabled:      &redactSensitiveFiles,
		ExtraSensitiveFilePatterns: sensitiveFilePatterns,
		SecretRulesPath:            filepath.Join(c.cfg.WorkingDir(), ".phosphor", "secret-rules.toml"),
	})
}

func (c *coordinator) buildTools(ctx context.Context, agent config.Agent, isSubAgent bool, registerTool func(fantasy.AgentTool)) ([]fantasy.AgentTool, error) {
	var allTools []fantasy.AgentTool

	// Interactive workspace trust gate: an untrusted repository's repo-local MCP
	// servers and custom tool definitions must not be registered. When the decision
	// denies them, the agent runs with only the built-in native tools.
	allowRepoTooling := config.WorkspaceToolingAllowed(c.cfg.WorkingDir())
	// Bash's description steers git/gh commands to the mediated tools; the
	// steering is only truthful for the tools this agent can actually
	// reach (workspace trust AND agent tool allowlist, and for gh the
	// presence of the gh binary).
	gitTooling := allowRepoTooling && slices.Contains(agent.AllowedTools, tools.GitToolName)
	ghTooling := allowRepoTooling && tools.GhAvailable() &&
		slices.Contains(agent.AllowedTools, tools.GhToolName)

	if slices.Contains(agent.AllowedTools, AgentToolName) {
		agentTool, err := c.agentTool(ctx, gitTooling, ghTooling)
		if err != nil {
			return nil, err
		}
		allTools = append(allTools, agentTool)
	}

	if slices.Contains(agent.AllowedTools, tools.AgenticFetchToolName) {
		agenticFetchTool, err := c.agenticFetchTool(ctx, nil)
		if err != nil {
			return nil, err
		}
		allTools = append(allTools, agenticFetchTool)
	}

	// One secured client for every network tool (fetch, download, and via
	// agentic_fetch the web_fetch/web_search pair). The transport enforces
	// the IP-block policy, the resolved-address dial gate, and the layered
	// host trust hierarchy with the TUI prompt fallback.
	networkClient := tools.NewSecuredHTTPClient(c.cfg.Config(), c.tuiAllowPrompt)

	// Get the model name for the agent
	modelID := ""
	if modelCfg, ok := c.cfg.Config().Models[agent.Model]; ok {
		if model := c.cfg.Config().GetModel(modelCfg.Provider, modelCfg.Model); model != nil {
			modelID = model.ID
		}
	}

	logFile := filepath.Join(c.cfg.Config().Options.DataDirectory, "logs", "phosphor.log")

	// Build hook runner if PreToolUse hooks are configured. Hooks run arbitrary
	// shell commands with the user's privileges, so they are part of the
	// repository's executable surface: an untrusted workspace's repo-local
	// PreToolUse hooks must not be constructed or fired, exactly like its
	// repo-local MCP servers and scheduled jobs.
	var hookRunner *hooks.Runner
	if allowRepoTooling {
		if preToolHooks := c.cfg.Config().Hooks[hooks.EventPreToolUse]; len(preToolHooks) > 0 {
			hookRunner = hooks.NewRunner(preToolHooks, c.cfg.WorkingDir(), c.cfg.WorkingDir())
		}
	}

	allTools = append(
		allTools,
		tools.NewUpdateGoalTool(c.goalService),
		tools.NewBashTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config().Tools.Bash, c.cfg.Config().Options.Attribution, modelID, c.redactionPolicy, gitTooling, ghTooling, config.EffectiveBashTimeout(c.cfg.Config())),
		tools.NewPhosphorInfoTool(c.cfg, c.lspManager, c.allSkills, c.activeSkills, c.skillTracker),
	)

	// Add phosphor_logs tool only when logging is enabled.
	if c.cfg.Config().Logging != nil && c.cfg.Config().Logging.Enabled {
		allTools = append(allTools, tools.NewPhosphorLogsTool(logFile))
	}

	// Add phosphor_trace only when the in-memory span ring is enabled, so
	// the default (unset) config keeps the tool list lean.
	if c.cfg.Config().Observability != nil && c.cfg.Config().Observability.MemoryBuffer > 0 {
		allTools = append(allTools, tools.NewPhosphorTraceTool())
	}

	allTools = append(
		allTools,
		tools.NewJobOutputTool(c.cfg.WorkingDir(), c.redactionPolicy),
		tools.NewJobKillTool(),
		tools.NewDownloadTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config(), networkClient),
		tools.NewEditTool(c.lspManager, c.permissions, c.history, c.filetracker, c.cfg.WorkingDir(), c.redactionPolicy),
		tools.NewMultiEditTool(c.lspManager, c.permissions, c.history, c.filetracker, c.cfg.WorkingDir(), c.redactionPolicy),
		tools.NewFetchTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config(), networkClient),
		tools.NewGlobTool(c.cfg.WorkingDir()),
		tools.NewGrepTool(c.cfg.WorkingDir(), c.cfg.Config().Tools.Grep, c.redactionPolicy),
		tools.NewScanSecretsTool(c.cfg.WorkingDir(), c.redactionPolicy),
		tools.NewReloadQueriesTool(c.cfg.WorkingDir()),
		tools.NewLsTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config().Tools.Ls),
		tools.NewSourcegraphTool(nil),
		tools.NewPhosphorDocsTool(),
		tools.NewTodosTool(c.sessions),
		tools.NewViewTool(c.lspManager, c.permissions, c.filetracker, c.skillTracker, c.cfg.WorkingDir(), c.redactionPolicy, c.cfg.Config().Options.SkillsPaths...),
		tools.NewViewNodeTool(c.cfg.WorkingDir()),
		tools.NewWriteTool(c.lspManager, c.permissions, c.history, c.filetracker, c.cfg.WorkingDir(), c.redactionPolicy),
		tools.NewAppendTool(c.lspManager, c.permissions, c.history, c.filetracker, c.cfg.WorkingDir(), c.redactionPolicy),
	)

	// Add the mediated git tool for trusted workspaces only: the tool runs
	// host-side with credentials, so an untrusted workspace must not
	// expose it. Non-git (greenfield) workspaces get access for `git
	// init` only; all other subcommands fail the workspace precondition
	// until a repository exists, and remote operations stay disabled until
	// the user configures an origin remote.
	if gitTooling {
		allTools = append(allTools, tools.NewGitTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config().Tools.Git, c.redactionPolicy, c.originPins, isSubAgent))
	}
	if ghTooling {
		// The mediated gh tool runs host-side with the host's GitHub
		// credential, pinned to the workspace repository via an
		// approved origin remote and host-injected --repo. The
		// multi-repo flag is read from the git config section so a
		// single switch governs both tools.
		allTools = append(allTools, tools.NewGhTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config().Tools.Gh, c.redactionPolicy, c.originPins, isSubAgent, c.cfg.Config().Tools.Git.MultipleReposAllowed()))
	}

	// Add LSP tools if user has configured LSPs or auto_lsp is enabled (nil or true).
	if len(c.cfg.Config().LSP) > 0 || c.cfg.Config().Options.AutoLSP == nil || *c.cfg.Config().Options.AutoLSP {
		allTools = append(allTools, tools.NewDiagnosticsTool(c.lspManager, c.cfg.WorkingDir()), tools.NewReferencesTool(c.lspManager, c.cfg.WorkingDir()), tools.NewLSPRestartTool(c.lspManager))
	}

	// Add structural search only when CGO is available (required for tree-sitter).
	if StructuralSearchAvailable {
		allTools = append(allTools, tools.NewStructuralSearchTool(c.cfg.WorkingDir(), c.cfg.Config().Options.Agent.StructuralSearchLanguages))
	}

	ft := c.cfg.Config().WorkspaceSearch.FullText
	if ft != nil && (ft.Enabled || ft.AutoIndexEnabled()) {
		allTools = append(allTools, tools.NewWorkspaceSearchTool(c.cfg.WorkingDir()))
	}

	// Add the memory vault tools when the feature is on. Only the primary agent
	// context may write: a subagent runs with primary=false so its throwaway goal or a
	// cron-style prompt cannot contaminate the shared vault, while recall still works.
	if memorytools.Enabled(c.cfg) {
		policy := memorytools.Policy(c.cfg)
		allTools = append(
			allTools,
			memorytools.NewMemoryTool(c.cfg, c.permissions, c.cfg.WorkingDir(), !isSubAgent, policy),
			memorytools.NewMemorySearchTool(c.cfg, c.cfg.WorkingDir()),
			memorytools.NewMemoryReadTool(c.cfg, c.cfg.WorkingDir()),
		)
	}

	if len(c.cfg.Config().MCP) > 0 && allowRepoTooling {
		allTools = append(
			allTools,
			tools.NewListMCPResourcesTool(c.cfg, c.permissions),
			tools.NewReadMCPResourceTool(c.cfg, c.permissions),
		)
	}

	var filteredTools []fantasy.AgentTool
	for _, tool := range allTools {
		if slices.Contains(agent.AllowedTools, tool.Info().Name) {
			filteredTools = append(filteredTools, tool)
		}
	}

	if allowRepoTooling {
		for _, tool := range tools.GetMCPTools(c.permissions, c.cfg, c.cfg.WorkingDir(), c.redactionPolicy) {
			if !mcpToolAllowed(agent, tool.MCP(), tool.MCPToolName()) {
				slog.Debug("MCP not allowed", "tool", tool.Name(), "agent", agent.Name)
				continue
			}
			filteredTools = append(filteredTools, tool)
		}
	} else {
		slog.Warn("Ignoring repo-local MCP tools: untrusted workspace", "working_dir", c.cfg.WorkingDir())
	}
	slices.SortFunc(filteredTools, func(a, b fantasy.AgentTool) int {
		return strings.Compare(a.Info().Name, b.Info().Name)
	})

	// Deferred tool schemas (G10): when tool_search is enabled, MCP tool
	// schemas stay out of the advertised list so the fixed prompt cost
	// stays flat regardless of MCP server count. The model discovers them
	// on demand through tool_search, which promotes a tool into the live
	// list once its schema has been looked up. This is purely client-side:
	// MCP servers advertise their tools normally and never need to know
	// about tool_search.
	var deferredTools []fantasy.AgentTool
	var deferredKeys []tools.DeferredToolKey
	if ts := c.cfg.Config().Options.Agent.ToolSearch; ts != nil && ts.Enabled &&
		slices.Contains(agent.AllowedTools, tools.ToolSearchToolName) {
		var advertised []fantasy.AgentTool
		for _, tool := range filteredTools {
			server, isMCP := mcpServerName(tool)
			if isMCP && toolSearchDefer(ts, tool.Info().Name, server) {
				deferredTools = append(deferredTools, tool)
				deferredKeys = append(deferredKeys, tools.DeferredToolKey{
					Server: server,
					Tool:   mcpRawToolName(tool),
				})
				continue
			}
			advertised = append(advertised, tool)
		}
		if len(deferredTools) > 0 {
			filteredTools = advertised
		}
	}

	// Wrap tools with hook interception for the top-level agent only.
	// Sub-agents (the `agent` task tool, `agentic_fetch`, etc.) run
	// without hook interception to avoid firing the user's hook N times
	// per delegated turn. The top-level invocation of the sub-agent tool
	// itself is still wrapped from the coder's side.
	filteredTools = wrapToolsWithHooks(filteredTools, hookRunner, isSubAgent, c.cfg.ActiveProfile())

	// Repair schema type mismatches (e.g. `true` for a boolean
	// parameter) before hook interception runs: applying this wrapper
	// directly over the hooks makes its Run repair the raw model input
	// first and hooks then inspect and may rewrite the repaired input.
	filteredTools = wrapToolsWithCoercion(filteredTools)

	// Outermost wrapper: re-anchors a drifting model on its open todo when
	// the tool result is produced, so the transcript stays append-only.
	filteredTools = wrapToolsWithTodoNudge(filteredTools, c.sessions)

	if len(deferredTools) > 0 {
		// Deferred tools run through the same wrapper chain so promoted
		// instances behave identically to directly advertised ones.
		deferredTools = wrapToolsWithHooks(deferredTools, hookRunner, isSubAgent, c.cfg.ActiveProfile())
		deferredTools = wrapToolsWithCoercion(deferredTools)
		deferredTools = wrapToolsWithTodoNudge(deferredTools, c.sessions)

		// The live resolver re-wraps the current MCP tool state on every
		// lookup so discovery and drift checks always see the freshest
		// schemas, even after an MCP tools refresh. It applies the same
		// AllowedMCP filter as the advertised list so a server the agent
		// may not use can never win a wrapped-name collision and leak
		// through tool_search.
		liveMCP := func() map[tools.DeferredToolKey]fantasy.AgentTool {
			var raw []fantasy.AgentTool
			var keys []tools.DeferredToolKey
			for _, tool := range tools.GetMCPTools(c.permissions, c.cfg, c.cfg.WorkingDir(), c.redactionPolicy) {
				if !mcpToolAllowed(agent, tool.MCP(), tool.MCPToolName()) {
					continue
				}
				raw = append(raw, tool)
				keys = append(keys, tools.DeferredToolKey{
					Server: tool.MCP(),
					Tool:   tool.MCPToolName(),
				})
			}
			live := wrapToolsWithHooks(raw, hookRunner, isSubAgent, c.cfg.ActiveProfile())
			live = wrapToolsWithCoercion(live)
			live = wrapToolsWithTodoNudge(live, c.sessions)
			// The wrapper chain maps each tool to exactly one wrapper, so
			// identity stays aligned with the wrapped slice by index.
			current := make(map[tools.DeferredToolKey]fantasy.AgentTool, len(live))
			for i, tool := range live {
				current[keys[i]] = tool
			}
			return current
		}
		registry := tools.NewDeferredToolRegistry(deferredKeys, liveMCP)
		// The gateway itself goes through the same wrapper chain as every
		// other top-level tool so PreToolUse hooks can gate tool_search
		// calls too.
		gateway := wrapToolsWithHooks([]fantasy.AgentTool{tools.NewToolSearchTool(registry, registerTool)}, hookRunner, isSubAgent, c.cfg.ActiveProfile())
		gateway = wrapToolsWithCoercion(gateway)
		gateway = wrapToolsWithTodoNudge(gateway, c.sessions)
		filteredTools = append(filteredTools, gateway...)
	}

	return filteredTools, nil
}

// mcpServerName reports the MCP server backing a wrapped tool, if any.
func mcpServerName(tool fantasy.AgentTool) (string, bool) {
	mcpTool, ok := tool.(interface{ MCP() string })
	if !ok {
		return ``, false
	}
	server := mcpTool.MCP()
	return server, server != ``
}

// mcpRawToolName reports the MCP tool name before wrapping.
func mcpRawToolName(tool fantasy.AgentTool) string {
	mcpTool, ok := tool.(interface{ MCPToolName() string })
	if !ok {
		return ``
	}
	return mcpTool.MCPToolName()
}

// mcpToolAllowed reports whether an agent may use the given MCP server
// tool. It applies the same AllowedMCP filter used for the advertised tool
// list, and it is shared by the live tool_search resolver so deferred
// discovery cannot reach tools the agent was never allowed to call.
func mcpToolAllowed(agent config.Agent, server, toolName string) bool {
	if agent.AllowedMCP == nil {
		// No MCP restrictions.
		return true
	}
	if len(agent.AllowedMCP) == 0 {
		// No MCPs allowed.
		return false
	}
	for mcp, allowedTools := range agent.AllowedMCP {
		if mcp != server {
			continue
		}
		if len(allowedTools) == 0 || slices.Contains(allowedTools, toolName) {
			return true
		}
	}
	return false
}

// toolSearchDefer decides whether a tool's schema is hidden behind
// tool_search. keep_loaded pins tools (by full name or server name) so they
// stay advertised directly, mirroring the alwaysLoad pinning other harnesses
// support.
func toolSearchDefer(ts *config.ToolSearchConfig, name, server string) bool {
	for _, keep := range ts.KeepLoaded {
		if keep == name || keep == server {
			return false
		}
	}
	return true
}

// TODO: when we support multiple agents we need to change this so that we pass in the agent specific model config
func (c *coordinator) buildAgentModels(ctx context.Context, isSubAgent bool) (Model, Model, error) {
	largeModelCfg, ok := c.cfg.Config().Models[config.SelectedModelTypeLarge]
	if !ok {
		return Model{}, Model{}, errLargeModelNotSelected
	}
	hasSmallModel := false
	var smallModelCfg config.SelectedModel
	if cfg, ok := c.cfg.Config().Models[config.SelectedModelTypeSmall]; ok {
		hasSmallModel = true
		smallModelCfg = cfg
	}

	largeProviderCfg, ok := c.cfg.Config().Providers.Get(largeModelCfg.Provider)
	if !ok {
		return Model{}, Model{}, errLargeModelProviderNotConfigured
	}

	largeProvider, err := c.buildProvider(largeProviderCfg, largeModelCfg, isSubAgent)
	if err != nil {
		return Model{}, Model{}, err
	}

	var largeCatwalkModel *catwalk.Model
	for _, m := range largeProviderCfg.Models {
		if m.ID == largeModelCfg.Model {
			largeCatwalkModel = &m
		}
	}
	if largeCatwalkModel == nil {
		return Model{}, Model{}, errLargeModelNotFound
	}

	largeModelID := largeModelCfg.Model
	if largeModelCfg.Provider == openrouter.Name && isExactoSupported(largeModelID) {
		largeModelID += ":exacto"
	}

	largeModel, err := largeProvider.LanguageModel(ctx, largeModelID)
	if err != nil {
		return Model{}, Model{}, err
	}

	if hasSmallModel {
		var smallCatwalkModel *catwalk.Model
		smallProviderCfg, ok := c.cfg.Config().Providers.Get(smallModelCfg.Provider)
		if !ok {
			return Model{}, Model{}, errSmallModelProviderNotConfigured
		}

		smallProvider, err := c.buildProvider(smallProviderCfg, smallModelCfg, true)
		if err != nil {
			return Model{}, Model{}, err
		}

		for _, m := range smallProviderCfg.Models {
			if m.ID == smallModelCfg.Model {
				smallCatwalkModel = &m
			}
		}

		if smallCatwalkModel == nil {
			return Model{}, Model{}, errSmallModelNotFound
		}

		smallModelID := smallModelCfg.Model
		if smallModelCfg.Provider == openrouter.Name && isExactoSupported(smallModelID) {
			smallModelID += ":exacto"
		}

		smallModel, err := smallProvider.LanguageModel(ctx, smallModelID)
		if err != nil {
			return Model{}, Model{}, err
		}

		return Model{
				Model:      largeModel,
				CatwalkCfg: *largeCatwalkModel,
				ModelCfg:   largeModelCfg,
				FlatRate:   largeProviderCfg.FlatRate,
			}, Model{
				Model:      smallModel,
				CatwalkCfg: *smallCatwalkModel,
				ModelCfg:   smallModelCfg,
				FlatRate:   smallProviderCfg.FlatRate,
			}, nil
	}

	// Small model not configured — large model will be used for title generation.
	return Model{
		Model:      largeModel,
		CatwalkCfg: *largeCatwalkModel,
		ModelCfg:   largeModelCfg,
		FlatRate:   largeProviderCfg.FlatRate,
	}, Model{}, nil
}

func (c *coordinator) buildAnthropicProvider(baseURL, apiKey string, headers map[string]string, providerID string) (fantasy.Provider, error) {
	var opts []anthropic.Option

	switch {
	case strings.HasPrefix(apiKey, "Bearer "):
		// NOTE: Prevent the SDK from picking up the API key from env.
		os.Setenv("ANTHROPIC_API_KEY", "")
		headers["Authorization"] = apiKey
	case providerID == string(catwalk.InferenceProviderMiniMax) || providerID == string(catwalk.InferenceProviderMiniMaxChina):
		// NOTE: Prevent the SDK from picking up the API key from env.
		os.Setenv("ANTHROPIC_API_KEY", "")
		headers["Authorization"] = "Bearer " + apiKey
	case apiKey != "":
		// X-Api-Key header
		opts = append(opts, anthropic.WithAPIKey(apiKey))
	}

	if len(headers) > 0 {
		opts = append(opts, anthropic.WithHeaders(headers))
	}

	if baseURL != "" {
		opts = append(opts, anthropic.WithBaseURL(baseURL))
	}

	opts = append(opts, anthropic.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	return anthropic.New(opts...)
}

func (c *coordinator) buildOpenaiProvider(baseURL, apiKey string, headers map[string]string) (fantasy.Provider, error) {
	opts := []openai.Option{
		openai.WithAPIKey(apiKey),
		openai.WithUseResponsesAPI(),
	}
	opts = append(opts, openai.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if len(headers) > 0 {
		opts = append(opts, openai.WithHeaders(headers))
	}
	if baseURL != "" {
		opts = append(opts, openai.WithBaseURL(baseURL))
	}
	return openai.New(opts...)
}

func (c *coordinator) buildOpenrouterProvider(_, apiKey string, headers map[string]string) (fantasy.Provider, error) {
	opts := []openrouter.Option{
		openrouter.WithAPIKey(apiKey),
	}
	opts = append(opts, openrouter.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if len(headers) > 0 {
		opts = append(opts, openrouter.WithHeaders(headers))
	}
	return openrouter.New(opts...)
}

func (c *coordinator) buildVercelProvider(_, apiKey string, headers map[string]string) (fantasy.Provider, error) {
	opts := []vercel.Option{
		vercel.WithAPIKey(apiKey),
	}
	opts = append(opts, vercel.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if len(headers) > 0 {
		opts = append(opts, vercel.WithHeaders(headers))
	}
	return vercel.New(opts...)
}

func (c *coordinator) buildOpenaiCompatProvider(baseURL, apiKey string, headers map[string]string, extraBody map[string]any, providerID string, isSubAgent bool) (fantasy.Provider, error) {
	opts := []openaicompat.Option{
		openaicompat.WithBaseURL(baseURL),
		openaicompat.WithAPIKey(apiKey),
	}

	// Set HTTP client based on provider and debug mode.
	var httpClient *http.Client
	switch providerID {
	case string(catwalk.InferenceProviderCopilot):
		opts = append(
			opts,
			openaicompat.WithUseResponsesAPI(),
			openaicompat.WithResponsesAPIFunc(func(modelID string) bool {
				return copilotResponsesModels[modelID]
			}),
		)
		httpClient = copilot.NewClient(isSubAgent, c.cfg.Config().Options.Debug)
	default:
		// Hardened transport for every non-Copilot OpenAI-compatible backend
		// (including custom/vLLM-style providers): bounds a stalled request so
		// it surfaces as a provider error instead of hanging the turn forever.
		httpClient = log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)
	}
	if httpClient != nil {
		opts = append(opts, openaicompat.WithHTTPClient(httpClient))
	}

	if len(headers) > 0 {
		opts = append(opts, openaicompat.WithHeaders(headers))
	}

	for extraKey, extraValue := range extraBody {
		opts = append(opts, openaicompat.WithSDKOptions(openaisdk.WithJSONSet(extraKey, extraValue)))
	}

	return openaicompat.New(opts...)
}

func (c *coordinator) buildAzureProvider(baseURL, apiKey string, headers map[string]string, options map[string]string) (fantasy.Provider, error) {
	opts := []azure.Option{
		azure.WithBaseURL(baseURL),
		azure.WithAPIKey(apiKey),
		azure.WithUseResponsesAPI(),
	}
	opts = append(opts, azure.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if options == nil {
		options = make(map[string]string)
	}
	if apiVersion, ok := options["apiVersion"]; ok {
		opts = append(opts, azure.WithAPIVersion(apiVersion))
	}
	if len(headers) > 0 {
		opts = append(opts, azure.WithHeaders(headers))
	}

	return azure.New(opts...)
}

func (c *coordinator) buildBedrockProvider(apiKey string, headers map[string]string, providerID string) (fantasy.Provider, error) {
	var opts []bedrock.Option
	opts = append(opts, bedrock.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if len(headers) > 0 {
		opts = append(opts, bedrock.WithHeaders(headers))
	}

	switch {
	case apiKey != "":
		opts = append(opts, bedrock.WithAPIKey(apiKey))
	case os.Getenv("AWS_BEARER_TOKEN_BEDROCK") != "":
		opts = append(opts, bedrock.WithAPIKey(os.Getenv("AWS_BEARER_TOKEN_BEDROCK")))
	default:
		// Skip, let the SDK do authentication.
	}

	switch providerID {
	case string(catwalk.InferenceProviderBedrockEurope):
		opts = append(opts, bedrock.WithRegion("eu-west-1"))
	default:
		opts = append(opts, bedrock.WithRegion("us-east-1"))
	}

	return bedrock.New(opts...)
}

func (c *coordinator) buildGoogleProvider(baseURL, apiKey string, headers map[string]string) (fantasy.Provider, error) {
	opts := []google.Option{
		google.WithBaseURL(baseURL),
		google.WithGeminiAPIKey(apiKey),
	}
	opts = append(opts, google.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if len(headers) > 0 {
		opts = append(opts, google.WithHeaders(headers))
	}
	return google.New(opts...)
}

func (c *coordinator) buildGoogleVertexProvider(headers map[string]string, options map[string]string) (fantasy.Provider, error) {
	var opts []google.Option
	opts = append(opts, google.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug)))
	if len(headers) > 0 {
		opts = append(opts, google.WithHeaders(headers))
	}

	project := options["project"]
	location := options["location"]

	opts = append(opts, google.WithVertex(project, location))

	return google.New(opts...)
}

func (c *coordinator) isAnthropicThinking(model config.SelectedModel) bool {
	if model.Think {
		return true
	}
	opts, err := anthropic.ParseOptions(model.ProviderOptions)
	return err == nil && opts.Thinking != nil
}

func (c *coordinator) buildProvider(providerCfg config.ProviderConfig, model config.SelectedModel, isSubAgent bool) (fantasy.Provider, error) {
	headers := maps.Clone(providerCfg.ExtraHeaders)
	if headers == nil {
		headers = make(map[string]string)
	}

	// handle special headers for anthropic
	if providerCfg.Type == anthropic.Name && c.isAnthropicThinking(model) {
		if v, ok := headers["anthropic-beta"]; ok {
			headers["anthropic-beta"] = v + ",interleaved-thinking-2025-05-14"
		} else {
			headers["anthropic-beta"] = "interleaved-thinking-2025-05-14"
		}
	}

	apiKey, _ := c.cfg.Resolve(providerCfg.APIKey)
	baseURL, _ := c.cfg.Resolve(providerCfg.BaseURL)
	config.RegisterSecret(apiKey)
	for hk, hv := range headers {
		config.RegisterCredentialValue(hk, hv)
	}

	switch providerCfg.ID {
	case string(catwalk.InferenceProviderOpenCodeGo), string(catwalk.InferenceProviderOpenCodeZen):
		if opencodeMessagesModels[model.Model] {
			baseURL = strings.TrimSuffix(baseURL, "/v1")
			return c.buildAnthropicProvider(baseURL, apiKey, headers, providerCfg.ID)
		}
	}

	switch providerCfg.Type {
	case openai.Name:
		return c.buildOpenaiProvider(baseURL, apiKey, headers)
	case anthropic.Name:
		return c.buildAnthropicProvider(baseURL, apiKey, headers, providerCfg.ID)
	case openrouter.Name:
		return c.buildOpenrouterProvider(baseURL, apiKey, headers)
	case vercel.Name:
		return c.buildVercelProvider(baseURL, apiKey, headers)
	case azure.Name:
		return c.buildAzureProvider(baseURL, apiKey, headers, providerCfg.ExtraParams)
	case bedrock.Name:
		return c.buildBedrockProvider(apiKey, headers, providerCfg.ID)
	case google.Name:
		return c.buildGoogleProvider(baseURL, apiKey, headers)
	case "google-vertex":
		return c.buildGoogleVertexProvider(headers, providerCfg.ExtraParams)
	case openaicompat.Name:
		switch providerCfg.ID {
		case string(catwalk.InferenceProviderZAI):
			if providerCfg.ExtraBody == nil {
				providerCfg.ExtraBody = map[string]any{}
			}
			providerCfg.ExtraBody["tool_stream"] = true
		}
		return c.buildOpenaiCompatProvider(baseURL, apiKey, headers, providerCfg.ExtraBody, providerCfg.ID, isSubAgent)
	default:
		// Known custom providers (litellm, ollama, omlx) are
		// openai-compat under the hood.
		if discover.IsKnownCustomProvider(string(providerCfg.Type)) {
			return c.buildOpenaiCompatProvider(baseURL, apiKey, headers, providerCfg.ExtraBody, providerCfg.ID, isSubAgent)
		}
		return nil, fmt.Errorf("provider type not supported: %q", providerCfg.Type)
	}
}

func isExactoSupported(modelID string) bool {
	supportedModels := []string{
		"moonshotai/kimi-k2-0905",
		"deepseek/deepseek-v3.1-terminus",
		"z-ai/glm-4.6",
		"openai/gpt-oss-120b",
		"qwen/qwen3-coder",
	}
	return slices.Contains(supportedModels, modelID)
}

// BeginAccepted reserves an accept slot for sessionID on the active
// agent and returns the ownership handle. It is the fire-and-forget
// dispatch path's only way to mark a run as accepted-but-not-yet-active
// so a cancel arriving before the run registers in activeRequests is not
// lost.
func (c *coordinator) BeginAccepted(sessionID string) *AcceptedRun {
	return c.currentAgent.BeginAccepted(sessionID)
}

func (c *coordinator) Cancel(sessionID string) {
	c.currentAgent.Cancel(sessionID)
}

func (c *coordinator) CancelAll() {
	parser.CloseWatcher()
	c.currentAgent.CancelAll()
}

func (c *coordinator) rebuildSystemPrompt(ctx context.Context, prompt *prompt.Prompt, largeModel Model, isSubAgent bool) (string, error) {
	if prompt == nil {
		return "", errors.New("prompt builder not initialized")
	}
	systemPrompt, err := prompt.Build(ctx, largeModel.Model.Provider(), largeModel.Model.Model(), c.cfg)
	if err != nil {
		return "", err
	}

	if !isSubAgent {
		caps := parser.GetCapabilities()
		if len(caps) > 0 {
			langFilter := c.cfg.Config().Options.Agent.StructuralSearchLanguages
			// Apply the same language filter used by the tool description.
			filterSet := make(map[string]bool, len(langFilter))
			for _, l := range langFilter {
				filterSet[l] = true
			}

			var sb strings.Builder
			sb.WriteString(systemPrompt)
			sb.WriteString("\n\nYou have the following custom AST search capabilities available in the structural_search tool:\n")
			for _, cap := range caps {
				if len(langFilter) > 0 && !filterSet[cap.Language] {
					continue
				}
				sb.WriteString(fmt.Sprintf("- ID: %s, Language: %s: %s\n", cap.ID, cap.Language, cap.Description))
			}
			systemPrompt = sb.String()
		}
	}

	// Inject the always-injected Tier-A memory window so durable decisions,
	// constraints and preferences carry into this session. It is a pure function of
	// the vault plus settings and is frozen for the prompt's lifetime, so it composes
	// with the provider prefix cache instead of being re-paid per turn. Subagents get
	// the recall tools but not the standing window, keeping their prompt lean.
	if !isSubAgent && memorytools.Enabled(c.cfg) {
		if block := memorytools.SystemBlock(ctx, c.cfg, c.cfg.WorkingDir()); block != "" {
			systemPrompt += "\n\n" + block
		}
	}

	return systemPrompt, nil
}

func (c *coordinator) reloadQueriesAndPrompt(ctx context.Context) {
	if err := parser.ReloadQueries(c.cfg.WorkingDir()); err != nil {
		slog.Error("Failed to reload queries during sync", "error", err)
	}

	if c.prompt == nil {
		return
	}

	systemPrompt, err := c.rebuildSystemPrompt(ctx, c.prompt, c.largeModel, false)
	if err != nil {
		slog.Error("Failed to build system prompt during reload", "error", err)
		return
	}

	if c.currentAgent != nil {
		c.currentAgent.SetSystemPrompt(systemPrompt)
	}
}

func (c *coordinator) ClearQueue(sessionID string) {
	c.currentAgent.ClearQueue(sessionID)
}

func (c *coordinator) IsBusy() bool {
	return c.currentAgent.IsBusy()
}

func (c *coordinator) IsSessionBusy(sessionID string) bool {
	return c.currentAgent.IsSessionBusy(sessionID)
}

// isSessionStateless checks whether the given session is marked as stateless.
// Stateless sessions skip history loading — the client already sent full
// context in the request body (e.g. OpenAI-compatible clients).
func (c *coordinator) isSessionStateless(ctx context.Context, sessionID string) (bool, error) {
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return sess.IsStateless, nil
}

func (c *coordinator) Model() Model {
	return c.currentAgent.Model()
}

func (c *coordinator) GoalRuntime() *goal.Runtime {
	return c.goalRuntime
}

func (c *coordinator) UpdateModels(ctx context.Context) error {
	// build the models again so we make sure we get the latest config
	large, small, err := c.buildAgentModels(ctx, false)
	if err != nil {
		return err
	}
	c.largeModel = large
	c.smallModel = small
	c.currentAgent.SetModels(large, small)

	agentCfg, ok := c.cfg.Config().Agents[config.AgentSystem]
	if !ok {
		return errSystemAgentNotConfigured
	}

	tools, err := c.buildTools(ctx, agentCfg, false, c.currentAgent.AddTool)
	if err != nil {
		return err
	}
	c.currentAgent.SetTools(tools)

	systemPrompt, err := c.rebuildSystemPrompt(ctx, c.prompt, large, false)
	if err != nil {
		return err
	}
	c.currentAgent.SetSystemPrompt(systemPrompt)

	var (
		reflectionEnabled      bool
		maxReflectionTurns     int
		maxTokensContinuations int
	)
	if c.cfg.ActiveProfile() == "fiduciary" {
		reflectionEnabled = true
	} else if c.cfg.Config().Options.Agent != nil {
		reflectionEnabled = c.cfg.Config().Options.Agent.EnableReflection
	}
	if c.cfg.Config().Options.Agent != nil {
		maxReflectionTurns = c.cfg.Config().Options.Agent.MaxTurns
		maxTokensContinuations = c.cfg.Config().Options.Agent.MaxTokensContinuations
	}
	c.currentAgent.SetReflection(reflectionEnabled, maxReflectionTurns)
	c.currentAgent.SetMaxTokensContinuations(maxTokensContinuations)

	return nil
}

func (c *coordinator) QueuedPrompts(sessionID string) int {
	return c.currentAgent.QueuedPrompts(sessionID)
}

func (c *coordinator) QueuedPromptsList(sessionID string) []string {
	return c.currentAgent.QueuedPromptsList(sessionID)
}

func (c *coordinator) Summarize(ctx context.Context, sessionID string) error {
	opts := c.cfg.Config().Options
	sumModel := "main"
	if opts != nil && opts.SummarizeModel != "" {
		sumModel = opts.SummarizeModel
	}

	switch sumModel {
	case "small":
		if c.smallModel.Model == nil {
			return c.summarizeWithModel(ctx, sessionID, c.largeModel)
		}
		return c.summarizeWithModel(ctx, sessionID, c.smallModel)
	default: // "main", "large"
		return c.summarizeWithModel(ctx, sessionID, c.largeModel)
	}
}

// getSummarizationPrompt loads the summarization prompt from the active profile,
// falling back to the embedded default template if the profile override is empty.
func getSummarizationPrompt(ctx context.Context, store *config.ConfigStore) string {
	p, err := prompt.NewPrompt("summarization", "")
	if err != nil {
		return ""
	}
	text, err := p.Build(ctx, "", "", store)
	if err == nil && strings.TrimSpace(text) != "" {
		return text
	}
	return ""
}

// summarizeWithModel runs summarization using the specified model (large or small).
func (c *coordinator) summarizeWithModel(ctx context.Context, sessionID string, model Model) error {
	// Look the provider up by its config ID (ModelCfg.Provider), the key that
	// Providers is stored under and what every other request path uses. The
	// fantasy model's Provider() returns the built-in provider name, which
	// differs from the config ID for custom/OpenAI-compatible/Copilot-style
	// providers and would make this lookup miss.
	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return errModelProviderNotConfigured
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		slog.Error("Failed to refresh OAuth2 token before summarize. Proceeding with existing token.", "error", err)
	}

	opts := getProviderOptions(model, providerCfg)
	return c.runWithUnauthorizedRetry(ctx, providerCfg, func() error {
		return c.currentAgent.Summarize(ctx, sessionID, opts)
	})
}

func (c *coordinator) GenerateTitle(ctx context.Context, sessionID, prompt string) {
	if c.currentAgent == nil {
		return
	}
	c.currentAgent.GenerateTitle(ctx, sessionID, prompt)
}

// refreshTokenIfExpired proactively refreshes the OAuth token if it has expired.
func (c *coordinator) refreshTokenIfExpired(ctx context.Context, providerCfg config.ProviderConfig) error {
	if providerCfg.OAuthToken == nil || !providerCfg.OAuthToken.IsExpired() {
		return nil
	}
	slog.Debug("Token needs to be refreshed", "provider", providerCfg.ID)
	return c.refreshOAuth2Token(ctx, providerCfg)
}

// runWithUnauthorizedRetry executes fn. If fn returns a 401 error, it
// attempts to refresh credentials and re-runs fn once. Returns the
// final error: from the retry if a retry was attempted, otherwise from
// the original run. Callers that need to notify the user on persistent
// failure should check isUnauthorized on the returned error.
func (c *coordinator) runWithUnauthorizedRetry(ctx context.Context, providerCfg config.ProviderConfig, fn func() error) error {
	err := fn()
	if err != nil && c.isUnauthorized(err) {
		if retryErr := c.retryAfterUnauthorized(ctx, providerCfg); retryErr == nil {
			return fn()
		}
	}
	return err
}

// retryAfterUnauthorized attempts to refresh credentials after receiving a 401
// and returns nil if retry should be attempted.
func (c *coordinator) retryAfterUnauthorized(ctx context.Context, providerCfg config.ProviderConfig) error {
	switch {
	case providerCfg.OAuthToken != nil:
		slog.Debug("Received 401. Refreshing token and retrying", "provider", providerCfg.ID)
		return c.refreshOAuth2Token(ctx, providerCfg)
	case strings.Contains(providerCfg.APIKeyTemplate, "$"):
		slog.Debug("Received 401. Refreshing API Key template and retrying", "provider", providerCfg.ID)
		return c.refreshApiKeyTemplate(ctx, providerCfg)
	default:
		return nil
	}
}

func (c *coordinator) isUnauthorized(err error) bool {
	var providerErr *fantasy.ProviderError
	return errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusUnauthorized
}

func (c *coordinator) isBadRequest(err error) bool {
	var providerErr *fantasy.ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusBadRequest {
		return false
	}
	// Only retry on known recoverable 400 errors. Some 400s are permanent
	// (model not found, invalid parameters) and retrying would create an
	// infinite loop.
	msg := strings.ToLower(providerErr.Message)
	return strings.Contains(msg, "tool") ||
		strings.Contains(msg, "malformed") ||
		strings.Contains(msg, "invalid json") ||
		strings.Contains(msg, "extra data") ||
		strings.Contains(msg, "context overflow") ||
		strings.Contains(msg, "max context") ||
		strings.Contains(msg, "too long") ||
		strings.Contains(msg, "overflow") ||
		strings.Contains(msg, "extra data") ||
		strings.Contains(msg, "parse error")
}

// injectToolObservation finds the last assistant message with tool calls in
// the session and injects a Tool Observation message so the model understands
// why the call failed. This is called before stripping the last tool call
// during 400 Bad Request recovery.
func (c *coordinator) injectToolObservation(ctx context.Context, sessionID string, err error) {
	msgs, listErr := c.messages.List(ctx, sessionID)
	if listErr != nil {
		slog.Warn("Failed to list messages for tool observation injection", "error", listErr, "session_id", sessionID)
		return
	}

	// Find the last assistant message with tool calls.
	var lastToolCallID, lastToolCallName string
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant {
			toolCalls := msgs[i].ToolCalls()
			if len(toolCalls) > 0 {
				lastToolCallID = toolCalls[len(toolCalls)-1].ID
				lastToolCallName = toolCalls[len(toolCalls)-1].Name
				break
			}
		}
	}

	if lastToolCallID == "" || lastToolCallName == "" {
		slog.Warn("No tool call found for tool observation injection", "session_id", sessionID)
		return
	}

	// Create and inject the Tool Observation message using the actual
	// tool call ID so it passes the orphan filter.
	observation := translateToObservation(err, lastToolCallName)
	toolResult := message.ToolResult{
		ToolCallID: lastToolCallID,
		Name:       lastToolCallName,
		Content:    observation,
		IsError:    true,
	}

	_, createErr := c.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:  message.Tool,
		Parts: []message.ContentPart{toolResult},
	})
	if createErr != nil {
		slog.Warn("Failed to inject tool observation", "error", createErr, "session_id", sessionID)
	}
}

// runWithStrippedLastToolCall retries the agent run with the last assistant
// tool call stripped from the conversation history. This is used as a
// fallback when the stored tool call input is malformed JSON and causes a
// persistent 400 Bad Request.
func (c *coordinator) runWithStrippedLastToolCall(ctx context.Context, sessionID string, call SessionAgentCall) (*fantasy.AgentResult, error) {
	stripCtx := WithStripLastToolCall(ctx)
	return c.currentAgent.Run(stripCtx, call)
}

func (c *coordinator) refreshOAuth2Token(ctx context.Context, providerCfg config.ProviderConfig) error {
	if err := c.cfg.RefreshOAuthToken(ctx, config.ScopeGlobal, providerCfg.ID); err != nil {
		slog.Error("Failed to refresh OAuth token after 401 error", "provider", providerCfg.ID, "error", err)
		return err
	}
	if err := c.UpdateModels(ctx); err != nil {
		return err
	}
	return nil
}

func (c *coordinator) refreshApiKeyTemplate(ctx context.Context, providerCfg config.ProviderConfig) error {
	newAPIKey, err := c.cfg.Resolve(providerCfg.APIKeyTemplate)
	if err != nil {
		slog.Error("Failed to re-resolve API key after 401 error", "provider", providerCfg.ID, "error", err)
		return err
	}

	providerCfg.APIKey = newAPIKey
	c.cfg.Config().Providers.Set(providerCfg.ID, providerCfg)

	if err := c.UpdateModels(ctx); err != nil {
		return err
	}
	return nil
}

// subAgentParams holds the parameters for running a sub-agent.
type subAgentParams struct {
	Agent          SessionAgent
	SessionID      string
	AgentMessageID string
	ToolCallID     string
	Prompt         string
	SessionTitle   string
	// SessionSetup is an optional callback invoked after session creation
	// but before agent execution, for custom session configuration.
	SessionSetup func(sessionID string)
}

// runSubAgent runs a sub-agent and handles session management and cost accumulation.
// It creates a sub-session, runs the agent with the given prompt, and propagates
// the cost to the parent session.
func (c *coordinator) runSubAgent(ctx context.Context, params subAgentParams) (fantasy.ToolResponse, error) {
	// Create sub-session
	agentToolSessionID := c.sessions.CreateAgentToolSessionID(params.AgentMessageID, params.ToolCallID)
	session, err := c.sessions.CreateTaskSession(ctx, agentToolSessionID, params.SessionID, params.SessionTitle)
	if err != nil {
		return fantasy.ToolResponse{}, fmt.Errorf("create session: %w", err)
	}

	// Call session setup function if provided
	if params.SessionSetup != nil {
		params.SessionSetup(session.ID)
	}

	// Get model configuration
	model := params.Agent.Model()
	maxTokens := model.CatwalkCfg.DefaultMaxTokens
	if model.ModelCfg.MaxTokens != 0 {
		maxTokens = model.ModelCfg.MaxTokens
	}

	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return fantasy.ToolResponse{}, errModelProviderNotConfigured
	}

	// Run the agent
	run := func() (*fantasy.AgentResult, error) {
		return params.Agent.Run(ctx, SessionAgentCall{
			SessionID:        session.ID,
			Prompt:           params.Prompt,
			MaxOutputTokens:  maxTokens,
			ProviderOptions:  getProviderOptions(model, providerCfg),
			Temperature:      model.ModelCfg.Temperature,
			TopP:             model.ModelCfg.TopP,
			TopK:             model.ModelCfg.TopK,
			FrequencyPenalty: model.ModelCfg.FrequencyPenalty,
			PresencePenalty:  model.ModelCfg.PresencePenalty,
			NonInteractive:   true,
		})
	}
	var result *fantasy.AgentResult
	err = c.runWithUnauthorizedRetry(ctx, providerCfg, func() error {
		var runErr error
		result, runErr = run()
		return runErr
	})
	if err != nil {
		return fantasy.NewTextErrorResponse(fmt.Sprintf("Failed to generate response: %s", err)), nil
	}

	// Update parent session cost on a best-effort basis. A failure here must
	// not discard the sub-agent output that was already produced.
	if err := c.updateParentSessionCost(ctx, session.ID, params.SessionID); err != nil {
		slog.Warn("Failed to update parent session cost",
			"child_session", session.ID,
			"parent_session", params.SessionID,
			"error", err,
		)
	}

	output := subAgentOutput(result)
	if output == "" {
		return fantasy.NewTextErrorResponse("Sub-agent completed but produced no text output."), nil
	}
	return fantasy.NewTextResponse(output), nil
}

func subAgentOutput(result *fantasy.AgentResult) string {
	if result == nil {
		return ""
	}
	return result.Response.Content.Text()
}

// updateParentSessionCost accumulates the cost from a child session to its parent session.
func (c *coordinator) updateParentSessionCost(ctx context.Context, childSessionID, parentSessionID string) error {
	childSession, err := c.sessions.Get(ctx, childSessionID)
	if err != nil {
		return fmt.Errorf("get child session: %w", err)
	}

	parentSession, err := c.sessions.Get(ctx, parentSessionID)
	if err != nil {
		return fmt.Errorf("get parent session: %w", err)
	}

	parentSession.Cost += childSession.Cost

	if _, err := c.sessions.Save(ctx, parentSession); err != nil {
		return fmt.Errorf("save parent session: %w", err)
	}

	return nil
}

// discoverSkills is a thin fallback wrapper used only when no
// skills.Manager has been threaded through to the coordinator. All
// production call sites (backend.CreateWorkspace, setupLocalWorkspace)
// run discovery in advance and pass the results via the manager;
// reaching this path means a caller bypassed both. It deliberately does
// NOT publish to the package-level broker — there are no subscribers in
// that case, so doing so would be misleading without delivering the
// snapshot anywhere useful.
func discoverSkills(cfg *config.ConfigStore) (allSkills, activeSkills []*skills.Skill) {
	opts := cfg.Config().Options
	var paths, disabled []string
	if opts != nil {
		paths = opts.SkillsPaths
		disabled = opts.DisabledSkills
	}
	var resolver func(string) (string, error)
	if r := cfg.Resolver(); r != nil {
		resolver = r.ResolveValue
	}
	allSkills, activeSkills, states := skills.DiscoverFromConfig(skills.DiscoveryConfig{
		SkillsPaths:    paths,
		DisabledSkills: disabled,
		Resolver:       resolver,
	})
	logDiscoveryStats(states, paths, allSkills, activeSkills, disabled)
	return allSkills, activeSkills
}

// logTurnSkillUsage emits a per-turn diagnostic line showing which skills
// (if any) were loaded during this turn and which looked relevant based on
// a cheap keyword match against the user prompt. The goal is to surface
// "should-have-loaded but didn't" situations for later analysis.
//
// Logged at Info level under component=skills; heavy fields are elided when
// there is nothing interesting to report.
func logTurnSkillUsage(
	sessionID string,
	prompt string,
	activeSkills []*skills.Skill,
	tracker *skills.Tracker,
	before []string,
) {
	if tracker == nil || len(activeSkills) == 0 {
		return
	}

	after := tracker.LoadedNames()

	beforeSet := make(map[string]bool, len(before))
	for _, n := range before {
		beforeSet[n] = true
	}
	var loadedThisTurn []string
	for _, n := range after {
		if !beforeSet[n] {
			loadedThisTurn = append(loadedThisTurn, n)
		}
	}

	slog.Info(
		"Skill turn summary",
		"component", "skills",
		"session_id", sessionID,
		"prompt_len", len(prompt),
		"active_total", len(activeSkills),
		"loaded_total", len(after),
		"loaded_this_turn", loadedThisTurn,
	)
}

// logDiscoveryStats emits a single structured log line summarising skill
// discovery for the current session. It is intentionally low-volume: one
// line per session start. Builtin vs user counts are derived from the
// SkillState.Path — builtin states use the "builtin/" embed prefix.
func logDiscoveryStats(
	states []*skills.SkillState,
	userPaths []string,
	allSkills, activeSkills []*skills.Skill,
	disabled []string,
) {
	var builtinOK, builtinErr, userOK, userErr int
	for _, s := range states {
		isBuiltin := strings.HasPrefix(s.Path, "builtin/")
		switch {
		case isBuiltin && s.State == skills.StateNormal:
			builtinOK++
		case isBuiltin && s.State == skills.StateError:
			builtinErr++
		case !isBuiltin && s.State == skills.StateNormal:
			userOK++
		case !isBuiltin && s.State == skills.StateError:
			userErr++
		}
	}

	activeNames := make([]string, 0, len(activeSkills))
	for _, s := range activeSkills {
		activeNames = append(activeNames, s.Name)
	}

	xml := skills.ToPromptXML(activeSkills)

	slog.Info(
		"Skill discovery complete",
		"component", "skills",
		"builtin_ok", builtinOK,
		"builtin_errors", builtinErr,
		"user_ok", userOK,
		"user_errors", userErr,
		"user_paths", len(userPaths),
		"deduped_total", len(allSkills),
		"active", len(activeSkills),
		"disabled", len(disabled),
		"prompt_bytes", len(xml),
		"prompt_tok_est", skills.ApproxTokenCount(xml),
		"active_names", activeNames,
	)
}
