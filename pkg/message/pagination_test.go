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

	for range 5 {
		_, err := s.Create(ctx, sessionID, CreateMessageParams{
			Role:  User,
			Parts: []ContentPart{TextContent{Text: "msg"}},
		})
		require.NoError(t, err)
	}

	require.NoError(t, svc.FlushAll(ctx))

	page, total, err := svc.ListPage(ctx, sessionID, 2, 0, false)
	require.NoError(t, err)
	require.Equal(t, 5, total)
	require.Len(t, page, 2)

	page2, _, err := svc.ListPage(ctx, sessionID, 2, 2, false)
	require.NoError(t, err)
	require.Len(t, page2, 2)

	page3, _, err := svc.ListPage(ctx, sessionID, 2, 4, false)
	require.NoError(t, err)
	require.Len(t, page3, 1)
}

func TestListPage_DescOrder(t *testing.T) {
	t.Parallel()

	svc, sessionID := newTestService(t)
	s := svc.(*service)

	ctx := t.Context()

	for range 3 {
		_, err := s.Create(ctx, sessionID, CreateMessageParams{
			Role:  User,
			Parts: []ContentPart{TextContent{Text: "x"}},
		})
		require.NoError(t, err)
	}
	require.NoError(t, svc.FlushAll(ctx))

	page, total, err := svc.ListPage(ctx, sessionID, 0, 0, true)
	require.NoError(t, err)
	require.Equal(t, 3, total)
	require.Len(t, page, 3)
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