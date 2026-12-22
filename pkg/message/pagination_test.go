package message

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListPage_BasicPagination(t *testing.T) {
	t.Parallel()

	svc, sessionID := newTestService(t)
	s := svc.(*service)

	ctx := t.Context()

	var ids []string
	for range 5 {
		msg, err := s.Create(ctx, sessionID, CreateMessageParams{
			Role:  User,
			Parts: []ContentPart{TextContent{Text: "msg"}},
		})
		require.NoError(t, err)
		ids = append(ids, msg.ID)
	}

	require.NoError(t, svc.FlushAll(ctx))

	// Ascending: pages should follow insertion order.
	page, total, err := svc.ListPage(ctx, sessionID, 2, 0, false)
	require.NoError(t, err)
	require.Equal(t, 5, total)
	require.Len(t, page, 2)
	require.Equal(t, ids[0], page[0].ID)
	require.Equal(t, ids[1], page[1].ID)

	page2, _, err := svc.ListPage(ctx, sessionID, 2, 2, false)
	require.NoError(t, err)
	require.Len(t, page2, 2)
	require.Equal(t, ids[2], page2[0].ID)
	require.Equal(t, ids[3], page2[1].ID)

	page3, _, err := svc.ListPage(ctx, sessionID, 2, 4, false)
	require.NoError(t, err)
	require.Len(t, page3, 1)
	require.Equal(t, ids[4], page3[0].ID)
}

func TestListPage_DescOrder(t *testing.T) {
	t.Parallel()

	svc, sessionID := newTestService(t)
	s := svc.(*service)

	ctx := t.Context()

	var ids []string
	for range 3 {
		msg, err := s.Create(ctx, sessionID, CreateMessageParams{
			Role:  User,
			Parts: []ContentPart{TextContent{Text: "x"}},
		})
		require.NoError(t, err)
		ids = append(ids, msg.ID)
	}
	require.NoError(t, svc.FlushAll(ctx))

	page, total, err := svc.ListPage(ctx, sessionID, 0, 0, true)
	require.NoError(t, err)
	require.Equal(t, 3, total)
	require.Len(t, page, 3)
	// Descending: newest first (reverse insertion order).
	require.Equal(t, ids[2], page[0].ID)
	require.Equal(t, ids[1], page[1].ID)
	require.Equal(t, ids[0], page[2].ID)
}

func TestListPage_OffsetBeyondTotal(t *testing.T) {
	t.Parallel()

	svc, sessionID := newTestService(t)
	s := svc.(*service)

	ctx := t.Context()

	_, err := s.Create(ctx, sessionID, CreateMessageParams{
		Role:  User,
		Parts: []ContentPart{TextContent{Text: "only"}},
	})
	require.NoError(t, err)
	require.NoError(t, svc.FlushAll(ctx))

	page, total, err := svc.ListPage(ctx, sessionID, 10, 5, false)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Len(t, page, 0)
}