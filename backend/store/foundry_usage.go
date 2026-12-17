package store

import (
	"context"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ListFoundryUsageDays is what the workspace's loads and questions spent on
// each UTC day from since on: loads by the day their jobs were created
// (SumFoundryGraphJobSpend's rows), questions by the day they were charged
// (SumFoundryQuestionSpend's, without reservations), so a month's days add
// up to its sums. Only days a task spent on, oldest first, loads before
// questions on a day. Each side reads through its spend index (workspace,
// time).
func (s *mysqlDB) ListFoundryUsageDays(ctx context.Context, workspaceID string, since time.Time) ([]model.FoundryUsageDay, error) {
	since = since.UTC()
	rows, err := s.db.QueryContext(ctx, `SELECT d, task, SUM(usd_micros) FROM (
  SELECT DATE_FORMAT(created_at, '%Y-%m-%d') AS d, 'loads' AS task, usd_micros FROM foundry_load_jobs
  WHERE workspace_id=? AND created_at >= ?
  UNION ALL
  SELECT DATE_FORMAT(charged_at, '%Y-%m-%d'), 'questions', usd_micros FROM foundry_questions
  WHERE workspace_id=? AND charged_at >= ?
) spend
GROUP BY d, task HAVING SUM(usd_micros) > 0
ORDER BY d, task`, workspaceID, since, workspaceID, since)
	if err != nil {
		return nil, fmt.Errorf("read foundry usage days: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []model.FoundryUsageDay
	for rows.Next() {
		var day, task string
		var spent int64
		if err := rows.Scan(&day, &task, &spent); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return nil, fmt.Errorf("read foundry usage day %q: %w", day, err)
		}
		out = append(out, model.FoundryUsageDay{Day: at, Task: model.FoundryUsageDayTask(task), USDMicros: spent})
	}
	return out, rows.Err()
}
