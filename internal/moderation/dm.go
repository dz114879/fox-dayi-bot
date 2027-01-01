package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/view"
	"fox-dayi-bot/templates"
	"strconv"
	"strings"
)

type caseNotice struct {
	templates.Snapshot
	Labels map[ID]string `json:",omitempty"`
	Parts  []string      `json:",omitempty"`
}

func (c Case) GuildLabel(id ID) string {
	if name := c.Notice.Labels[id]; name != "" {
		return view.Text(name, 100)
	}
	return "服务器 " + id.String()
}
func (c Case) RoleLabel(id ID) string {
	if name := c.Notice.Labels[id]; name != "" {
		return "@" + view.Text(name, 100)
	}
	return fmt.Sprintf("<@&%d>", id)
}
func dmKind(part int) string {
	if part == 1 {
		return "dm"
	}
	return fmt.Sprintf("dm_%04d", part)
}
func dmPart(kind string) int {
	if kind == "dm" {
		return 1
	}
	if suffix, ok := strings.CutPrefix(kind, "dm_"); ok {
		n, _ := strconv.Atoi(suffix)
		return n
	}
	return 0
}
func (e *Engine) queueDM(ctx context.Context, tx *sql.Tx, c Case) error {
	items, err := actions(ctx, tx, "case_id=? AND op='remove' AND state='done'", c.ID)
	if err != nil {
		return err
	}
	var total int
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(sum(weight),0) FROM cases WHERE effective=1 AND user_id=?", c.Source.Author.String()).Scan(&total); err != nil {
		return err
	}
	var lines []string
	for _, scope := range c.Scopes {
		var roles []string
		for _, a := range items {
			if a.Guild == scope.Guild {
				roles = append(roles, c.RoleLabel(a.Role))
			}
		}
		if len(roles) > 0 {
			lines = append(lines, "- "+c.GuildLabel(scope.Guild)+"（"+strings.Join(roles, "、")+"）")
		}
	}
	if len(lines) == 0 || c.Notice.Body == "" {
		return community.ErrInvalid
	}
	c.Notice.Parts = c.Notice.Direct(strings.Join(lines, "\n"), c.Weight, total, false)
	raw, err := json.Marshal(c.Notice)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE cases SET notice=? WHERE id=?", string(raw), c.ID); err != nil {
		return err
	}
	for i := range c.Notice.Parts {
		if err = e.queue(ctx, tx, c.ID, dmKind(i+1), c.Source.Author); err != nil {
			return err
		}
	}
	return nil
}
func (r Report) DMProgress() string {
	done := 0
	var issue string
	for _, d := range r.Deliveries {
		if n := dmPart(d.Kind); n > 0 {
			switch d.Outcome {
			case community.Done:
				done++
			case community.Failed:
				issue = fmt.Sprintf(" · 第 %d 段失败", n)
			case community.Unknown:
				issue = fmt.Sprintf(" · 第 %d 段待核对", n)
			}
		}
	}
	if len(r.Notice.Parts) == 0 {
		return ""
	}
	return fmt.Sprintf("成员私信 · 已送达 %d/%d 段%s", done, len(r.Notice.Parts), issue)
}
