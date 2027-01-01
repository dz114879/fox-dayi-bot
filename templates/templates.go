// Package templates owns the shared notice catalog and immutable case copy.
package templates

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"fox-dayi-bot/internal/view"
)

type Reason struct {
	ID, Name, Essay, Public string
	Disabled                bool
}
type Essay struct {
	ID, Name, Body string
	Disabled       bool
}
type Set struct {
	Revision                        int64 `json:"-"`
	Default, Public, Verify, Appeal string
	Reasons                         []Reason
	Essays                          []Essay
}
type Snapshot struct{ Reason, Name, Body, Verify, Appeal, Specific, Public string }

// Seed is explicitly curated by an operator, never inferred from an old template.
type Seed struct {
	Third, Cloud, Flush, Verify, Appeal, Public string
	Specific                                    map[string]string
}

func (s Seed) Catalog() (Set, error) {
	c := Set{Default: "third", Public: s.Public, Verify: s.Verify, Appeal: s.Appeal,
		Essays:  []Essay{{ID: "third", Name: "第三方 API", Body: s.Third}, {ID: "cloud", Name: "付费云酒馆", Body: s.Cloud}, {ID: "flush", Name: "劝冲水", Body: s.Flush}},
		Reasons: []Reason{{ID: "third", Name: "违规第三方", Essay: "third"}, {ID: "cloud", Name: "付费云酒馆", Essay: "cloud"}, {ID: "flush", Name: "劝冲水", Essay: "flush"}, {ID: "plug", Name: "假插头", Essay: "third"}, {ID: "custom", Name: "自定义", Essay: "third"}}}
	for k, v := range s.Specific {
		i := c.ReasonIndex(k)
		if i < 0 {
			return Set{}, errors.New("未知的公开说明项目")
		}
		c.Reasons[i].Public = v
	}
	return c, c.Validate()
}
func (c Set) ReasonIndex(id string) int {
	for i, r := range c.Reasons {
		if r.ID == id {
			return i
		}
	}
	return -1
}
func (c Set) EssayIndex(id string) int {
	for i, e := range c.Essays {
		if e.ID == id {
			return i
		}
	}
	return -1
}
func required(s string, n int) bool {
	return strings.TrimSpace(s) != "" && view.Units(s) <= n && utf8.ValidString(s)
}
func (c Set) Validate() error {
	if !required(c.Verify, 4000) || !required(c.Appeal, 4000) {
		return errors.New("验证指引和规则申诉说明均须填写，最多各 4000 字符")
	}
	def := c.ReasonIndex(c.Default)
	custom := c.ReasonIndex("custom")
	if def < 0 || c.Reasons[def].Disabled || custom < 0 || custom != len(c.Reasons)-1 || c.Reasons[custom].Disabled || c.Reasons[custom].Name != "自定义" {
		return errors.New("默认原因必须可选，自定义必须启用并排最后")
	}
	names := map[string]bool{}
	num := 0
	for i, e := range c.Essays {
		if !required(e.ID, 80) || e.ID == "auto" || c.EssayIndex(e.ID) != i || !required(e.Name, 80) || names[e.Name] || !required(e.Body, 4000) {
			return errors.New("小作文须有唯一名称，正文不能为空或超过 4000 字符")
		}
		names[e.Name] = true
		if !e.Disabled {
			num++
		}
	}
	if num > 24 {
		return errors.New("最多启用 24 篇小作文，请先停用其他项目")
	}
	clear(names)
	num = 0
	var refs []string
	for i, r := range c.Reasons {
		if !required(r.ID, 80) || c.ReasonIndex(r.ID) != i || !required(r.Name, 80) || names[r.Name] {
			return errors.New("原因须有唯一名称，最多 80 字符")
		}
		names[r.Name] = true
		j := c.EssayIndex(r.Essay)
		if j < 0 {
			return errors.New("小作文不存在")
		}
		if !r.Disabled {
			num++
			if c.Essays[j].Disabled {
				refs = append(refs, r.Name)
			}
		}
		reason := r.Name
		if r.ID == "custom" {
			reason = strings.Repeat("字", 500)
		}
		if !FitsPublic(reason, r.Public, c.Public) {
			return fmt.Errorf("%s 的公告组合超过 2000 字符（含编号和计次预留）", r.Name)
		}
	}
	if num > 25 {
		return errors.New("最多启用 24 个预设原因")
	}
	if len(refs) > 0 {
		return fmt.Errorf("请先改绑：%s", strings.Join(refs, "、"))
	}
	return nil
}
func (c Set) Resolve(key, custom, essay string) (Snapshot, error) {
	i := c.ReasonIndex(key)
	if i < 0 || c.Reasons[i].Disabled {
		return Snapshot{}, errors.New("原因不可用")
	}
	r := c.Reasons[i]
	reason := r.Name
	if key == "custom" {
		reason = strings.TrimSpace(custom)
		if !required(reason, 500) {
			return Snapshot{}, errors.New("请填写 1～500 字的自定义原因")
		}
	}
	if essay == "auto" {
		essay = r.Essay
	}
	j := c.EssayIndex(essay)
	if j < 0 || c.Essays[j].Disabled {
		return Snapshot{}, errors.New("正文不可用")
	}
	e := c.Essays[j]
	if !FitsPublic(reason, r.Public, c.Public) {
		return Snapshot{}, errors.New("公告过长")
	}
	return Snapshot{reason, e.Name, e.Body, c.Verify, c.Appeal, r.Public, c.Public}, nil
}

var ErrMissing = errors.New("尚未初始化处罚文案，请先离线核对并导入")

func Load(ctx context.Context, db *sql.DB) (Set, error) {
	var c Set
	var raw string
	err := db.QueryRowContext(ctx, "SELECT revision,document FROM notice_settings WHERE id=1").Scan(&c.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrMissing
	}
	if err != nil {
		return c, err
	}
	if json.Unmarshal([]byte(raw), &c) != nil {
		return c, errors.New("处罚文案损坏")
	}
	return c, c.Validate()
}
func Initialize(ctx context.Context, db *sql.DB, c Set) error {
	if err := c.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT INTO notice_settings(id,revision,document) VALUES(1,1,?)", string(raw))
	if err != nil {
		return errors.New("文案已初始化或数据库写入失败，未覆盖原配置")
	}
	return nil
}
func Ready(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return ErrMissing
	}
	rows, err := db.QueryContext(ctx, `SELECT id,phase,notice FROM cases c WHERE phase IN ('waiting','preparing','executing','review') OR EXISTS(SELECT 1 FROM deliveries WHERE scope='case/'||c.id AND (kind IN ('public','dm') OR kind GLOB 'dm_[0-9]*') AND state='queued')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var blocked []string
	for rows.Next() {
		var id int64
		var phase string
		var raw sql.NullString
		var s Snapshot
		if err := rows.Scan(&id, &phase, &raw); err != nil {
			return err
		}
		if !raw.Valid || json.Unmarshal([]byte(raw.String), &s) != nil || s.Body == "" || s.Verify == "" || s.Appeal == "" {
			blocked = append(blocked, fmt.Sprintf("#%d (%s)", id, phase))
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(blocked) > 0 {
		return fmt.Errorf("切换前请核对旧预约或待投递文案：%s", strings.Join(blocked, "、"))
	}
	_, err = Load(ctx, db)
	return err
}
