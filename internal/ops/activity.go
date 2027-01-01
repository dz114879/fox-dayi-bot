package ops

import (
	"context"
	"database/sql"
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
