package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
)

// Only the offline migration tool uses these flags. Read names and notes via
// stdin, never in process arguments. The report contains normalized hosts only.
func stage(ctx context.Context, path string, in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(in, catalog.MaxBatchBytes+1))
	if err != nil {
		return catalog.ErrBatch
	}
	plan, err := catalog.ParseBatch(data)
	if err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(struct {
		Total, Unique int
		Blocked       bool
		Notices       []catalog.Notice
	}{plan.Total, len(plan.Add), plan.Blocked, plan.Notices}); err != nil {
		return err
	}
	if plan.Blocked {
		return catalog.ErrConflict
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return errors.New("暂存文件已存在或目录不可写")
	}
	if err = file.Close(); err != nil {
		return err
	}
	store, err := catalog.Open(ctx, path)
	if err != nil {
		return err
	}
	defer store.Close()
	if err = store.Apply(ctx, catalog.Actor{User: "offline", Guild: "offline"}, plan); err != nil {
		return errors.New("暂存名单写入失败")
	}
	for _, want := range plan.Add {
		got, err := store.Lookup(ctx, want.Host)
		got.Revision = ""
		if err != nil || got != want {
			return errors.New("运行时名单核对失败")
		}
	}
	return nil
}

type verified struct {
	ID, Serial          int64
	User, Phase, Origin string
	Effective           bool
	Time                int64
}
type auditStage struct {
	Good, Bad      int
	Counts, Active map[string]int
	Cases          []verified
}

func verifyStage(ctx context.Context, path string, out io.Writer) error {
	if f, err := os.Stat(path); err != nil || !f.Mode().IsRegular() || f.Size() == 0 {
		return errors.New("请提供暂存库")
	}
	store, err := catalog.OpenReadOnly(ctx, path)
	if err != nil {
		return err
	}
	defer store.Close()
	db := store.DB()
	var ok string
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ok); err != nil || ok != "ok" {
		return errors.New("SQLite 完整性检查失败")
	}
	if err = db.QueryRowContext(ctx, "SELECT 1 FROM pragma_foreign_key_check LIMIT 1").Scan(&ok); !errors.Is(err, sql.ErrNoRows) {
		return errors.New("暂存库外键异常")
	}
	report := auditStage{Active: map[string]int{}, Counts: map[string]int{}, Cases: []verified{}}
	if report.Good, report.Bad, err = store.Counts(ctx); err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, "SELECT DISTINCT user_id FROM cases ORDER BY user_id")
	if err != nil {
		return err
	}
	var users []string
	for rows.Next() {
		var u string
		if err = rows.Scan(&u); err != nil {
			rows.Close()
			return err
		}
		users = append(users, u)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	// The synthetic principal is scoped to this offline instance. No config,
	// Discord client, queue, notifier or worker is created.
	e := moderation.Engine{DB: db, Config: &config.Config{Owner: 1, Guilds: map[moderation.ID]config.Guild{1: {}}}}
	p := moderation.Principal{Guild: 1, User: 1}
	for _, id := range users {
		u, err := config.ID(id)
		if err != nil {
			return errors.New("目标 ID 无效")
		}
		for offset := 0; ; offset += 100 {
			page, err := e.History(ctx, p, u, offset, 100)
			if err != nil {
				return fmt.Errorf("读取暂存历史失败")
			}
			report.Counts[id] = page.Effective
			report.Active[id] = page.Active
			for _, c := range page.Cases {
				report.Cases = append(report.Cases, verified{c.ID, c.Serial, id, c.Phase, c.Origin, c.Effective, c.CreatedMS})
			}
			if offset+len(page.Cases) >= page.Total {
				break
			}
		}
	}
	return json.NewEncoder(out).Encode(report)
}
