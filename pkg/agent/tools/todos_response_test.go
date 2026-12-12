package tools

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/pkg/db"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/stretchr/testify/require"
)

// TestTodosToolResponseCarriesOpenList pins the prompt-cache P1 contract:
// the freshest open todo list rides the tool result instead of the system
// prompt, so the transcript stays append-only.
func TestTodosToolResponseCarriesOpenList(t *testing.T) {
	t.Parallel()
	conn, err := db.Connect(t.Context(), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	sessions := session.NewService(db.New(conn), conn)
	sess, err := sessions.Create(t.Context(), "todos-response")
	require.NoError(t, err)

	tool := NewTodosTool(sessions)
	ctx := context.WithValue(t.Context(), SessionIDContextKey, sess.ID)
	resp, err := tool.Run(ctx, fantasy.ToolCall{
		ID:   "call-1",
		Name: TodosToolName,
		Input: `{"todos":[` +
			`{"content":"Fix the cache","status":"in_progress","active_form":"Fixing the cache"},` +
			`{"content":"All done","status":"completed","active_form":"Done"}]}`,
	})
	require.NoError(t, err)
	require.Contains(t, resp.Content, "<todo_list>")
	require.Contains(t, resp.Content, "Fixing the cache")
	require.NotContains(t, resp.Content, "All done")
}
// TestTodosToolPersistsViaTargetedWrite verifies the todos tool writes
// through UpdateTodos (targeted todos-only write) rather than a full-row
// Save. The targeted write must persist the todos and must not disturb
// other session columns (title, usage), which a full-row read-modify-write
// could clobber when a concurrent writer (e.g. GenerateTitle) lands in the
// read/write window. See todo_reconcile.go for the same hazard note.
func TestTodosToolPersistsViaTargetedWrite(t *testing.T) {
	t.Parallel()
	conn, err := db.Connect(t.Context(), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	sessions := session.NewService(db.New(conn), conn)
	sess, err := sessions.Create(t.Context(), "todos-targeted")
	require.NoError(t, err)

	// Simulate a concurrent title/usage writer landing before the todos
	// tool writes. A full-row Save from the tool would rewrite these from
	// its own (stale) snapshot; the targeted write leaves them alone.
	require.NoError(t, sessions.UpdateTitleAndUsage(t.Context(), sess.ID, "Concurrent Title", 100, 50, 0.75))

	tool := NewTodosTool(sessions)
	ctx := context.WithValue(t.Context(), SessionIDContextKey, sess.ID)
	_, err = tool.Run(ctx, fantasy.ToolCall{
		ID:   "call-1",
		Name: TodosToolName,
		Input: `{"todos":[` +
			`{"content":"Task A","status":"completed","active_form":"Done A"},` +
			`{"content":"Task B","status":"in_progress","active_form":"Doing B"}]}`,
	})
	require.NoError(t, err)

	got, err := sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)

	// Todos persisted correctly.
	require.Len(t, got.Todos, 2)
	require.Equal(t, "Task A", got.Todos[0].Content)
	require.Equal(t, session.TodoStatusCompleted, got.Todos[0].Status)
	require.Equal(t, "Task B", got.Todos[1].Content)
	require.Equal(t, session.TodoStatusInProgress, got.Todos[1].Status)

	// Title/usage untouched by the todos write.
	require.Equal(t, "Concurrent Title", got.Title)
	require.Equal(t, int64(100), got.PromptTokens)
	require.Equal(t, int64(50), got.CompletionTokens)
}