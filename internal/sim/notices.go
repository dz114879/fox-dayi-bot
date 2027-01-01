package sim

import (
	"context"
	"database/sql"
	"errors"
	"fox-dayi-bot/templates"
)

// SeedNotices is only used with disposable test and rehearsal databases.
func SeedNotices(ctx context.Context, db *sql.DB) error {
	if _, err := templates.Load(ctx, db); !errors.Is(err, templates.ErrMissing) {
		return err
	}
	c, err := (templates.Seed{Third: "第三方 API演练正文", Cloud: "付费云酒馆演练正文", Flush: "劝冲水演练正文", Verify: "模拟重新验证指引", Appeal: "模拟规则与申诉"}).Catalog()
	if err != nil {
		return err
	}
	return templates.Initialize(ctx, db, c)
}
