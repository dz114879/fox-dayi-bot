// Package community defines the Discord operations the job engines need.
// It does not keep a member cache. An error reading a member does not mean
// that they have left the guild.
package community

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/config"
)

type ID = snowflake.ID
type Principal struct {
	Guild, User ID
	Roles       []ID
	Name        string
}

func (p Principal) Tier(c *config.Config) config.Tier { return c.Authorize(p.Guild, p.User, p.Roles) }

var (
	ErrDenied      = errors.New("当前账号或服务器没有操作权限")
	ErrUnavailable = errors.New("暂时无法确认 Discord 状态")
	ErrInvalid     = errors.New("请求内容或目标无效")
)

type Member struct {
	Present, Bot bool
	Roles        []ID
	Name         string
}

type Channel struct {
	Guild, ID ID
	// Missing is authoritative (e.g. channel deleted), not a transport error.
	Missing, PrivateThread, Voice bool
}

type Reader interface {
	Member(context.Context, ID, ID) (Member, error)
	Channel(context.Context, ID) (Channel, error)
}

// Current re-evaluates a scheduled actor, independently of whoever manages
// the task today. An unavailable membership is different from a confirmed exit.
func Current(ctx context.Context, c *config.Config, r Reader, guild, user ID) (Principal, error) {
	p := Principal{Guild: guild, User: user}
	if _, ok := c.Guilds[guild]; !ok {
		return p, ErrDenied
	}
	m, err := r.Member(ctx, guild, user)
	if err != nil {
		return p, ErrUnavailable
	}
	p.Roles = m.Roles
	p.Name = m.Name
	if !m.Present || m.Bot || p.Tier(c) < config.Trusted {
		return p, ErrDenied
	}
	return p, nil
}

type Scope struct {
	Guild ID   `json:"guild"`
	Roles []ID `json:"roles"`
}

func Scopes(c *config.Config, guild ID) []Scope {
	g, ok := c.Guilds[guild]
	if !ok {
		return nil
	}
	result := []Scope{{guild, slices.Clone(g.Remove)}}
	if g.Group != "" {
		for id, peer := range c.Guilds {
			if id != guild && peer.Group == g.Group {
				result = append(result, Scope{id, slices.Clone(peer.Remove)})
			}
		}
		slices.SortFunc(result[1:], func(a, b Scope) int { return cmp.Compare(a.Guild, b.Guild) })
	}
	return result
}

// Intersect prevents an appointment silently growing its reach after a reload.
func Intersect(original, current []Scope) []Scope {
	var out []Scope
	for _, before := range original {
		for _, now := range current {
			if before.Guild != now.Guild {
				continue
			}
			keep := Scope{Guild: before.Guild}
			for _, role := range before.Roles {
				if slices.Contains(now.Roles, role) {
					keep.Roles = append(keep.Roles, role)
				}
			}
			out = append(out, keep)
			break
		}
	}
	return out
}

type Message struct {
	Guild, Channel, ID, Author ID
	Bot                        bool
	Name                       string
}

func (m Message) Link() string {
	return fmt.Sprintf("https://discord.com/channels/%d/%d/%d", m.Guild, m.Channel, m.ID)
}

// ParseMessageLink extracts only the location, not the author or access rights.
func ParseMessageLink(s string) (Message, bool) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" || u.Fragment != "" {
		return Message{}, false
	}
	switch strings.ToLower(u.Host) {
	case "discord.com", "canary.discord.com", "ptb.discord.com", "discordapp.com":
	default:
		return Message{}, false
	}
	parts := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	if len(parts) != 5 || parts[0] != "" || parts[1] != "channels" {
		return Message{}, false
	}
	g, e1 := config.ID(parts[2])
	c, e2 := config.ID(parts[3])
	m, e3 := config.ID(parts[4])
	return Message{Guild: g, Channel: c, ID: m}, e1 == nil && e2 == nil && e3 == nil
}

type Access struct {
	View, History, Connect, ThreadMember, ManageThreads bool
}

func (a Access) CanRead(c Channel) bool {
	return !c.Missing && a.View && a.History && (!c.Voice || a.Connect) && (!c.PrivateThread || a.ThreadMember || a.ManageThreads)
}

type MessageReader interface {
	Reader
	Access(context.Context, ID, ID) (Access, error)
	Message(context.Context, ID, ID) (Message, error)
}

// CheckSourceAccess verifies current permissions even when Discord already
// supplied the target message with a context-menu interaction.
func CheckSourceAccess(ctx context.Context, c *config.Config, r MessageReader, p Principal, bot, guild, ch ID) error {
	if p.Tier(c) < config.Trusted || p.Guild != guild || ch == 0 || bot == 0 {
		return ErrDenied
	}
	channel, err := r.Channel(ctx, ch)
	if err != nil {
		return ErrUnavailable
	}
	if channel.ID != ch || channel.Guild != guild || channel.Missing {
		return ErrDenied
	}
	for _, user := range []ID{p.User, bot} {
		perm, err := r.Access(ctx, ch, user)
		if err != nil || !perm.CanRead(channel) {
			return ErrDenied
		}
	}
	return nil
}

func ReadSource(ctx context.Context, c *config.Config, r MessageReader, p Principal, bot, guild, ch, id ID) (Message, error) {
	if id == 0 {
		return Message{}, ErrDenied
	}
	if err := CheckSourceAccess(ctx, c, r, p, bot, guild, ch); err != nil {
		return Message{}, err
	}
	m, err := r.Message(ctx, ch, id)
	if err != nil || m.Channel != ch || m.ID != id || m.Guild != guild || m.Author == 0 || m.Bot || m.Author == bot {
		return Message{}, ErrInvalid
	}
	return m, nil
}

// For every mutating call, an ambiguous outcome MUST be classified Unknown.
// No adapter may retry a request that might have reached Discord.
type Outcome string

const (
	Queued  Outcome = "queued"
	Skipped Outcome = "skipped"
	Done    Outcome = "done"
	Failed  Outcome = "failed"
	Unknown Outcome = "unknown"
)

type Receipt struct {
	Outcome Outcome
	ID      ID
	// Snapshot is true only when Discord returned a native message snapshot.
	Snapshot bool
}

type TextFile struct{ Name, Text string }

type Delivery struct {
	Files  []TextFile
	Kind   string
	CaseID int64
	// Guild identifies the destination; Source.Guild is the original message's guild.
	Guild, Channel, Message, User ID
	Source                        Message
	Title, Text, Footer           string
}

type Sender interface {
	Deliver(context.Context, Delivery) Receipt
}

type Change struct {
	ActionID, CaseID  int64
	Attempt           int
	Guild, User, Role ID
	Restore           bool
}

type Platform interface {
	Reader
	Sender
	ChangeRole(context.Context, Change) Outcome
	RoleExists(context.Context, ID, ID) (bool, error)
}
