package ops

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// The application records command counts only after the first interaction
// response. Fixed event names are the only other possible keys.
func Record(db *sql.DB, at time.Time, problem *Code) error {
	kind := "command"
	if problem != nil {
		kind = problem.String()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	_, err := db.ExecContext(ctx, `INSERT INTO daily_operations(day,kind,amount) VALUES(?,?,1)
 ON CONFLICT(day,kind) DO UPDATE SET amount=amount+1`, at.In(Beijing).Format(time.DateOnly), kind)
	return err
}

func activity(ctx context.Context, s Status) string {
	fallback := fmt.Sprintf("今日累计 · %s\n本进程命令 · %d　异常 · %d", Unknown, s.Today, s.Errors)
	if s.DB == nil {
		return fallback
	}
	day := s.Now.In(Beijing)
	start, end := day.AddDate(0, 0, -6).Format(time.DateOnly), day.Format(time.DateOnly)
	rows, err := s.DB.QueryContext(ctx, `SELECT kind,sum(amount),sum(CASE WHEN day=? THEN amount ELSE 0 END)
 FROM daily_operations WHERE day BETWEEN ? AND ? GROUP BY kind ORDER BY 3 DESC,kind`, end, start, end)
	if err != nil {
		return fallback
	}
	defer rows.Close()
	var today, issues, week, errors int64
	var kinds []string
	for rows.Next() {
		var kind string
		var n, now int64
		if err = rows.Scan(&kind, &n, &now); err != nil {
			return fallback
		}
		if kind == "command" {
			today, week = now, n
			continue
		}
		issues += now
		errors += n
		if now > 0 {
			kinds = append(kinds, fmt.Sprintf("%s %d", kind, now))
		}
	}
	if rows.Err() != nil {
		return fallback
	}
	summary := fmt.Sprintf("今日命令 · %d　异常 · %d（北京时间）\n近 7 天命令 · %d　异常 · %d", today, issues, week, errors)
	if len(kinds) > 0 {
		summary += "\n今日异常 · " + strings.Join(kinds, "　")
	}
	return summary
}
