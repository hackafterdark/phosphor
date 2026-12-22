package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/hackafterdark/phosphor/internal/app"
	"github.com/hackafterdark/phosphor/internal/backend"
	"github.com/hackafterdark/phosphor/internal/proto"
	"github.com/hackafterdark/phosphor/pkg/db"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/stretchr/testify/require"
)

func TestHandleGetWorkspaceSessionMessages_Pagination(t *testing.T) {
	t.Parallel()

	conn, err := db.Connect(t.Context(), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	q := db.New(conn)
	sessions := session.NewService(q, conn)
	sess, err := sessions.Create(t.Context(), "test-session")
	require.NoError(t, err)

	msgSvc := message.NewService(q)

	var ids []string
	for range 7 {
		msg, err := msgSvc.Create(t.Context(), sess.ID, message.CreateMessageParams{
			Role:  message.User,
			Parts: []message.ContentPart{message.TextContent{Text: "msg"}},
		})
		require.NoError(t, err)
		ids = append(ids, msg.ID)
	}
	require.NoError(t, msgSvc.FlushAll(t.Context()))

	a := &app.App{Messages: msgSvc}
	ws := &backend.Workspace{
		ID:   uuid.New().String(),
		Path: t.TempDir(),
		App:  a,
	}
	backend.SetWorkspaceShutdownFnForTest(ws, func() {})

	b := backend.New(t.Context(), nil, nil)
	backend.InsertWorkspaceForTest(b, ws)

	srv := &Server{}
	srv.backend = b
	srv.installHandler()
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	baseURL := hs.URL + "/v1/workspaces/" + ws.ID + "/sessions/" + sess.ID + "/messages"

	t.Run("default_limit_50", func(t *testing.T) {
		resp, err := http.Get(baseURL)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var page proto.MessagePage
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Equal(t, 7, page.Pagination.Total)
		require.Equal(t, 50, page.Pagination.Limit)
		require.Equal(t, 0, page.Pagination.Offset)
		require.False(t, page.Pagination.HasMore)
		require.Len(t, page.Messages, 7)
	})

	t.Run("limit_3_offset_0", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?limit=3")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var page proto.MessagePage
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Equal(t, 7, page.Pagination.Total)
		require.Equal(t, 3, page.Pagination.Limit)
		require.True(t, page.Pagination.HasMore)
		require.Len(t, page.Messages, 3)
	})

	t.Run("limit_3_offset_3", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?limit=3&offset=3")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var page proto.MessagePage
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Equal(t, 7, page.Pagination.Total)
		require.Equal(t, 3, page.Pagination.Offset)
		require.True(t, page.Pagination.HasMore)
		require.Len(t, page.Messages, 3)
	})

	t.Run("last_page_no_more", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?limit=3&offset=6")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var page proto.MessagePage
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Equal(t, 7, page.Pagination.Total)
		require.False(t, page.Pagination.HasMore)
		require.Len(t, page.Messages, 1)
	})

	t.Run("order_asc", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?limit=0&order=asc")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var page proto.MessagePage
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Equal(t, "asc", page.Pagination.Order)
		require.Equal(t, 7, page.Pagination.Total)
		require.Len(t, page.Messages, 7)
		// Verify ascending order matches insertion order.
		for i, msg := range page.Messages {
			require.Equal(t, ids[i], msg.ID, "message at index %d should match insertion order", i)
		}
	})

	t.Run("order_desc_default", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?limit=3")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var page proto.MessagePage
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Equal(t, "desc", page.Pagination.Order)
		require.Len(t, page.Messages, 3)
		// Descending: first message should be the last inserted.
		require.Equal(t, ids[6], page.Messages[0].ID)
		require.Equal(t, ids[5], page.Messages[1].ID)
		require.Equal(t, ids[4], page.Messages[2].ID)
	})

	t.Run("invalid_limit", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?limit=abc")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("negative_offset", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?offset=-1")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("invalid_order", func(t *testing.T) {
		resp, err := http.Get(baseURL + "?order=foo")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})
}