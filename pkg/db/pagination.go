package db

import (
	"context"
	"fmt"
)

const messagePageColumns = `id, session_id, role, parts, model, created_at, updated_at, finished_at, provider, is_summary_message`

func (q *Queries) CountSessionMessages(ctx context.Context, sessionID string) (int, error) {
	var count int
	err := q.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM messages WHERE session_id = ?",
		sessionID,
	).Scan(&count)
	return count, err
}

func (q *Queries) ListSessionMessagesPage(ctx context.Context, sessionID string, limit int, offset int, desc bool) ([]Message, error) {
	orderBy := "ASC"
	if desc {
		orderBy = "DESC"
	}
	rows, err := q.db.QueryContext(ctx,
		fmt.Sprintf("SELECT %s FROM messages WHERE session_id = ? ORDER BY rowid %s LIMIT ? OFFSET ?", messagePageColumns, orderBy),
		sessionID, limit, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Message{}
	for rows.Next() {
		var i Message
		if err := rows.Scan(
			&i.ID,
			&i.SessionID,
			&i.Role,
			&i.Parts,
			&i.Model,
			&i.CreatedAt,
			&i.UpdatedAt,
			&i.FinishedAt,
			&i.Provider,
			&i.IsSummaryMessage,
		); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}