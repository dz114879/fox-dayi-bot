// Package config loads non-secret settings. Discord credentials are read only by main.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/disgoorg/snowflake/v2"
	"github.com/pelletier/go-toml/v2"
)

const DefaultWiki = "https://naoleiwiki.pages.dev"

type Tier uint8

const (
	Denied Tier = iota
	User
	Trusted
	Owner
)

type Wiki struct {
	BaseURL string `toml:"base_url"`
	Limit   int    `toml:"limit"`
}

type OCR struct {
	Enabled    bool   `toml:"enabled"`
	Executable string `toml:"executable"`
	Queue      int    `toml:"queue"`
}
type Workflows struct {
	Broadcast  bool `toml:"broadcast"`
	Moderation bool `toml:"moderation"`
}

type file struct {
	Workflows Workflows `toml:"workflows"`
	Enforce   bool      `toml:"enforce_residency"`
	OCR       OCR       `toml:"ocr"`
	Templates string    `toml:"templates"`

	Owner    string `toml:"owner_id"`
	Database string `toml:"database"`
	Wiki     Wiki   `toml:"wiki"`
	Guilds   []struct {
		ID         string   `toml:"id"`
		Users      []string `toml:"trusted_users"`
		Roles      []string `toml:"trusted_roles"`
		Group      string   `toml:"link_group"`
		Management *string  `toml:"management_guild_id"`
		Remove     []string `toml:"remove_roles"`
		Logs       []string `toml:"log_channels"`
		Vote       string   `toml:"vote_channel"`
	} `toml:"guilds"`
}

type Guild struct {
	Group        string
	Management   snowflake.ID
	Remove, Logs []snowflake.ID
	Vote         snowflake.ID
	Users        []snowflake.ID
	Roles        []snowflake.ID
}

type Config struct {
	Workflows Workflows
	Enforce   bool
	OCR       OCR
	Templates string
	Owner     snowflake.ID
	Database  string
	Wiki      Wiki
	Guilds    map[snowflake.ID]Guild
}

func ID(s string) (snowflake.ID, error) {
	id, err := strconv.ParseUint(s, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != s {
		return 0, errors.New("需要有效的十进制 Discord ID")
	}
	return snowflake.ID(id), nil
}

func list(values []string) ([]snowflake.ID, error) {
	ids := make([]snowflake.ID, 0, len(values))
	for _, v := range values {
		id, err := ID(v)
		if err != nil || slices.Contains(ids, id) {
			return nil, errors.New("ID 无效或重复")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("无法打开配置文件，请核对 -config 路径及读取权限")
	}
	defer f.Close()
	raw := file{OCR: OCR{Executable: "tesseract", Queue: 3}, Wiki: Wiki{BaseURL: DefaultWiki, Limit: 5}}
	if err := toml.NewDecoder(f).DisallowUnknownFields().Decode(&raw); err != nil {
		var syntax *toml.DecodeError
		if errors.As(err, &syntax) {
			line, col := syntax.Position()
			return nil, fmt.Errorf("TOML 配置错误（第 %d 行，第 %d 列），请核对格式及字段类型", line, col)
		}
		return nil, errors.New("配置文件含未知字段或格式错误，请对照 config.example.toml")
	}
	owner, err := ID(raw.Owner)
	if err != nil {
		return nil, fmt.Errorf("owner_id 无效，%w", err)
	}
	if len(raw.Guilds) == 0 {
		return nil, errors.New("至少配置一个 [[guilds]]")
	}
	if strings.TrimSpace(raw.Database) == "" || strings.ContainsRune(raw.Database, 0) || raw.Database == ":memory:" || strings.HasPrefix(raw.Database, "file:") {
		return nil, errors.New("database 必须是持久化 SQLite 文件路径")
	}
	if !filepath.IsAbs(raw.Database) {
		raw.Database = filepath.Join(filepath.Dir(path), raw.Database)
	}
	raw.Wiki.BaseURL = strings.TrimRight(raw.Wiki.BaseURL, "/")
	u, err := url.Parse(raw.Wiki.BaseURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("wiki.base_url 应为 HTTPS 站点地址，去掉账号、查询参数和片段")
	}
	if raw.Wiki.Limit < 1 || raw.Wiki.Limit > 50 {
		return nil, errors.New("wiki.limit 范围为 1～50")
	}
	if raw.OCR.Queue < 0 || raw.OCR.Queue > 12 || strings.TrimSpace(raw.OCR.Executable) == "" {
		return nil, errors.New("ocr.queue 范围为 0～12，executable 需指定识别程序")
	}
	if raw.Templates != "" && !filepath.IsAbs(raw.Templates) {
		raw.Templates = filepath.Join(filepath.Dir(path), raw.Templates)
	}
	cfg := &Config{Workflows: raw.Workflows, Enforce: raw.Enforce, OCR: raw.OCR, Templates: raw.Templates, Owner: owner, Database: raw.Database, Wiki: raw.Wiki, Guilds: make(map[snowflake.ID]Guild)}
	linkedRemovals := make(map[string]bool)
	for i, row := range raw.Guilds {
		id, err := ID(row.ID)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个 guilds.id 无效", i+1)
		}
		if _, ok := cfg.Guilds[id]; ok {
			return nil, fmt.Errorf("第 %d 个 guilds.id 重复", i+1)
		}
		users, err := list(row.Users)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个 guilds.trusted_users %w", i+1, err)
		}
		roles, err := list(row.Roles)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个 guilds.trusted_roles %w", i+1, err)
		}
		if slices.Contains(roles, id) {
			return nil, fmt.Errorf("第 %d 个服务器的 trusted_roles 包含 @everyone，请指定答疑组", i+1)
		}
		remove, err := list(row.Remove)
		if err != nil || slices.Contains(remove, id) {
			return nil, fmt.Errorf("第 %d 个 guilds.remove_roles 无效", i+1)
		}
		logs, err := list(row.Logs)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个 guilds.log_channels 无效", i+1)
		}
		var vote snowflake.ID
		if row.Vote != "" {
			vote, err = ID(row.Vote)
			if err != nil {
				return nil, fmt.Errorf("第 %d 个 guilds.vote_channel 无效", i+1)
			}
		}
		if strings.TrimSpace(row.Group) != row.Group {
			return nil, fmt.Errorf("第 %d 个 guilds.link_group 含首尾空格", i+1)
		}
		var management snowflake.ID
		if row.Management != nil {
			management, err = ID(*row.Management)
			if err != nil {
				return nil, fmt.Errorf("第 %d 个 guilds.management_guild_id 无效", i+1)
			}
		}
		cfg.Guilds[id] = Guild{Users: users, Roles: roles, Group: row.Group, Management: management, Remove: remove, Logs: logs, Vote: vote}
		if row.Group != "" && len(remove) > 0 {
			linkedRemovals[row.Group] = true
		}
	}
	// Resolve after all guilds are known: the management guild may appear last.
	for id, g := range cfg.Guilds {
		host, management := cfg.Management(id)
		if host == 0 {
			return nil, fmt.Errorf("服务器 %d 的 management_guild_id 必须指向同一非空 link_group 内已配置 log_channels 且未委托的其他服务器，本服不得设置 log_channels 或 vote_channel", id)
		}
		if cfg.Workflows.Moderation && len(management.Logs) == 0 && (len(g.Remove) > 0 || linkedRemovals[g.Group]) {
			return nil, fmt.Errorf("服务器 %d 可触发本服或联动处罚，须配置 log_channels 留证", id)
		}
	}
	return cfg, nil
}

// Management resolves evidence and voting destinations in one hop. An invalid
// delegation must never fall back to the triggering guild.
func (c *Config) Management(source snowflake.ID) (snowflake.ID, Guild) {
	g, ok := c.Guilds[source]
	if !ok || source == 0 {
		return 0, Guild{}
	}
	if g.Management == 0 {
		return source, g
	}
	host, ok := c.Guilds[g.Management]
	if !ok || host.Management != 0 || g.Group == "" || host.Group != g.Group || len(host.Logs) == 0 || len(g.Logs) != 0 || g.Vote != 0 {
		return 0, Guild{}
	}
	return g.Management, host
}

// Authorize uses the member roles on this interaction, never a previous session.
func (c *Config) Authorize(guild, user snowflake.ID, roles []snowflake.ID) Tier {
	g, ok := c.Guilds[guild]
	if !ok || user == 0 || guild == 0 {
		return Denied
	}
	if user == c.Owner {
		return Owner
	}
	if slices.Contains(g.Users, user) {
		return Trusted
	}
	for _, r := range roles {
		if slices.Contains(g.Roles, r) {
			return Trusted
		}
	}
	return User
}
