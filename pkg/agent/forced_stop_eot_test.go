package agent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/stretchr/testify/require"
)

// Control-token material is built via the split-part helpers in
// sanitization_test.go (specialToken for the raw angle-pipe form, bracketToken
// for the inert bracket notation) so no raw control-token bigram ever appears
// in this file's source bytes.

// TestLooksLikeMidGenerationCutoff pins the genuine-truncation signals that
// keep the mid-generation cutoff recovery alive: empty content a control token
// cut off before any answer started, and an unclosed fenced code block. A
// complete response — even one that merely leaked a trailing end-of-turn
// marker — is not a cutoff.
func TestLooksLikeMidGenerationCutoff(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		msg  *message.Message
		want bool
	}{
		{
			"empty content with no tool calls is a cutoff",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: ""},
			}},
			true,
		},
		{
			"whitespace-only content is a cutoff",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "  \n "},
			}},
			true,
		},
		{
			"unclosed code fence is a cutoff",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "Here is code:\n```python\nprint(1)\n"},
			}},
			true,
		},
		{
			"closed code fence is not a cutoff",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "Here is code:\n```python\nprint(1)\n```\n"},
			}},
			false,
		},
		{
			"complete text is not a cutoff",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "The answer is 42."},
			}},
			false,
		},
		{
			"empty text with a tool call is not a cutoff",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: ""},
				message.ToolCall{ID: "1", Name: "bash", Input: "{}"},
			}},
			false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, looksLikeMidGenerationCutoff(tc.msg))
		})
	}
}

// TestResolveForcedStopRecovery is the table-driven core of the fix: a trailing
// end-of-turn marker on an otherwise complete response is a normal completion
// (strip the marker, do not continue), while a genuinely truncated output still
// triggers the mid-generation cutoff recovery.
func TestResolveForcedStopRecovery(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		msg           *message.Message
		wantContinue  bool
		wantChanged   bool
		wantFinalText string
	}{
		{
			"complete answer with trailing bracket EOT is a normal completion",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "The answer is 42." + bracketToken("im_end")},
			}},
			false, true, "The answer is 42.",
		},
		{
			"complete answer with trailing raw EOT is a normal completion",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "The answer is 42." + specialToken("im_end")},
			}},
			false, true, "The answer is 42.",
		},
		{
			"repeated trailing EOT markers are all stripped",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "The answer is 42." + bracketToken("im_end") + specialToken("im_end")},
			}},
			false, true, "The answer is 42.",
		},
		{
			"completed thinking plus trailing EOT is a normal completion",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.ReasoningContent{Thinking: "Let me think about this.", FinishedAt: 12345},
				message.TextContent{Text: bracketToken("im_end")},
			}},
			false, true, "",
		},
		{
			"tool call plus trailing EOT is a normal completion",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.ToolCall{ID: "1", Name: "bash", Input: "{}", Finished: true},
				message.TextContent{Text: bracketToken("im_end")},
			}},
			false, true, "",
		},
		{
			"truncated output with unclosed fence still recovers",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "Here is code:\n```python\nprint(1)\n" + bracketToken("im_end")},
			}},
			true, false, "Here is code:\n```python\nprint(1)\n" + bracketToken("im_end"),
		},
		{
			"empty content cut off mid-thought still recovers",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.ReasoningContent{Thinking: "Let me think.", FinishedAt: 12345},
				message.TextContent{Text: ""},
			}},
			true, false, "",
		},
		{
			"complete answer with no marker is left alone",
			&message.Message{Role: message.Assistant, Parts: []message.ContentPart{
				message.TextContent{Text: "The answer is 42."},
			}},
			false, false, "The answer is 42.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			continueTurn, changed := resolveForcedStopRecovery(tc.msg)
			require.Equal(t, tc.wantContinue, continueTurn)
			require.Equal(t, tc.wantChanged, changed)
			require.Equal(t, tc.wantFinalText, tc.msg.Content().Text)
		})
	}
}

// eotNoopInput is the (never-used) input shape for the dummy tool that gives
// the turn's model call a non-empty tool set.
type eotNoopInput struct {
	Value string `json:"value"`
}

// eotLeakModel replays the confirmed failure shape: a local inference engine
// that delivers the model's own end-of-turn boundary as content, gluing a raw
// control token to the tail of an otherwise complete assistant message.
type eotLeakModel struct {
	calls atomic.Int32
}

func (m *eotLeakModel) Provider() string { return "fake" }
func (m *eotLeakModel) Model() string    { return "fake-model" }

func (m *eotLeakModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	return &fantasy.Response{
		Content:      fantasy.ResponseContent{fantasy.TextContent{Text: "done"}},
		FinishReason: fantasy.FinishReasonStop,
	}, nil
}

func (m *eotLeakModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	// The post-run session-title generator fires on this same model from a
	// background goroutine; its calls carry no tools and are not part of the
	// turn, so they are not counted.
	if len(call.Tools) == 0 {
		return func(yield func(fantasy.StreamPart) bool) {
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, Delta: "eot leak test"})
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
		}, nil
	}
	m.calls.Add(1)
	leaked := "The answer is 42." + specialToken("im_end")
	return func(yield func(fantasy.StreamPart) bool) {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "1"}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "1", Delta: leaked}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "1"}) {
			return
		}
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
	}, nil
}

func (m *eotLeakModel) GenerateObject(ctx context.Context, call fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, context.Canceled
}

func (m *eotLeakModel) StreamObject(ctx context.Context, call fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, context.Canceled
}

// TestRun_TrailingEOTMarkerTreatedAsNormalCompletion is the end-to-end
// regression for the reported bug: a local engine (vLLM's Rust frontend among
// them) fails to strip the model's end-of-turn boundary, so a normal completion
// arrives with a raw control token glued to its tail. Before the fix, the
// cutoff guard mistook that trailing marker for a mid-generation cutoff and
// queued a "continue" reminder; the model emitted the same boundary on the next
// turn and the turn retried in a loop. The properties that must survive future
// refactors: the trailing marker is stripped from the stored message, and no
// forced-stop continuation is queued (the model is called exactly once).
func TestRun_TrailingEOTMarkerTreatedAsNormalCompletion(t *testing.T) {
	// Not parallel: this test owns the global slog default via captureLogs and
	// must not interleave with other parallel captures.
	buf, restore := captureLogs(t)
	defer restore()

	env := testEnv(t)
	model := &eotLeakModel{}
	// A registered tool makes the turn's model call carry a tool set, which is
	// how the model distinguishes a real turn from the tool-less title
	// generator's calls (see eotLeakModel.Stream). The tool is never invoked:
	// the model streams text only.
	dummy := fantasy.NewAgentTool(
		"noop",
		"noop tool",
		func(ctx context.Context, input eotNoopInput, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse("ok"), nil
		},
	)
	sa := testSessionAgent(t, env, model, model, "system", dummy).(*sessionAgent)

	sess, err := env.sessions.Create(t.Context(), "session")
	require.NoError(t, err)

	accept := sa.BeginAccepted(sess.ID)
	result, err := sa.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		Prompt:    "what is the answer?",
		Accepted:  accept,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	logs := buf.String()
	require.Contains(t, logs, "Stripped trailing end-of-turn marker from assistant response")
	require.NotContains(t, logs, "raw ChatML control token mid-generation, queueing an automatic continuation",
		"a trailing EOT marker on a complete response must not trigger the cutoff continuation")

	// The model must be called exactly once: no forced-stop recursion.
	require.Equal(t, int32(1), model.calls.Load(), "the turn must complete without a continuation re-entry")

	// The stored assistant message must carry the cleaned text, never the
	// leaked boundary, or it is replayed to the model on the next turn.
	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var assistantText string
	var sawAssistant bool
	for _, m := range msgs {
		if m.Role != message.Assistant {
			continue
		}
		sawAssistant = true
		assistantText = m.Content().Text
	}
	require.True(t, sawAssistant, "the assistant message must be persisted")
	require.Equal(t, "The answer is 42.", assistantText,
		"the trailing end-of-turn marker must be stripped from the stored history")
	require.False(t, strings.Contains(assistantText, "im_end"),
		"no end-of-turn marker material may survive into the stored history")
}
