package agent

import (
	"context"
	_ "embed"
	"errors"
	"slices"

	"charm.land/fantasy"
	"go.opentelemetry.io/otel/attribute"

	"github.com/hackafterdark/phosphor/pkg/agent/prompt"
	"github.com/hackafterdark/phosphor/pkg/agent/tools"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/otel"
)

//go:embed templates/agent_tool.md
var agentToolDescription string

type AgentParams struct {
	Prompt string `json:"prompt" description:"The task for the agent to perform"`
}

const (
	AgentToolName = "agent"
)

func (c *coordinator) agentTool(ctx context.Context, gitTooling, ghTooling bool) (fantasy.AgentTool, error) {
	agentCfg, ok := c.cfg.Config().Agents[config.AgentTask]
	if !ok {
		return nil, errors.New("task agent not configured")
	}
	prompt, err := taskPrompt(
		prompt.WithWorkingDir(c.cfg.WorkingDir()),
		prompt.WithStructuralSearchAvailable(
			StructuralSearchAvailable && slices.Contains(agentCfg.AllowedTools, tools.StructuralSearchToolName),
		),
		prompt.WithWorkspaceSearchAvailable(
			slices.Contains(agentCfg.AllowedTools, tools.WorkspaceSearchToolName) &&
				c.cfg.Config().WorkspaceSearch != nil &&
				c.cfg.Config().WorkspaceSearch.FullText != nil &&
				(c.cfg.Config().WorkspaceSearch.FullText.Enabled || c.cfg.Config().WorkspaceSearch.FullText.AutoIndexEnabled()),
		),
		prompt.WithGitTooling(gitTooling),
		prompt.WithGhTooling(ghTooling),
	)
	if err != nil {
		return nil, err
	}

	agent, err := c.buildAgent(ctx, prompt, agentCfg, true)
	if err != nil {
		return nil, err
	}
	return fantasy.NewParallelAgentTool(
		AgentToolName,
		agentToolDescription,
		func(ctx context.Context, params AgentParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			ctx, span := otel.StartSpan(ctx, "execute_tool "+AgentToolName)
			defer span.End()
			span.SetAttributes(
				attribute.String("gen_ai.tool.name", AgentToolName),
				attribute.String("gen_ai.tool.call.id", call.ID),
				attribute.String("gen_ai.tool.call.arguments", tools.RedactTraceArg(call.Input)),
			)
			if params.Prompt == "" {
				return fantasy.NewTextErrorResponse("prompt is required"), nil
			}

			sessionID := tools.GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.ToolResponse{}, errors.New("session id missing from context")
			}

			agentMessageID := tools.GetMessageFromContext(ctx)
			if agentMessageID == "" {
				return fantasy.ToolResponse{}, errors.New("agent message id missing from context")
			}

			return c.runSubAgent(ctx, subAgentParams{
				Agent:          agent,
				SessionID:      sessionID,
				AgentMessageID: agentMessageID,
				ToolCallID:     call.ID,
				Prompt:         params.Prompt,
				SessionTitle:   "New Agent Session",
			})
		},
	), nil
}
