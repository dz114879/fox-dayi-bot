// Package sim provides an in-memory Discord boundary for tests and rehearsal.
// It has no HTTP client, token, Gateway or fallback to a real server.
package sim

import (
	"context"
	"slices"
	"sync"

	"fox-dayi-bot/internal/community"
)

type ID = community.ID
type Pair struct{ Guild, User ID }

type Discord struct {
	mu           sync.Mutex
	Members      map[Pair]community.Member
	Channels     map[ID]community.Channel
	Permissions  map[Pair]community.Access
	Messages     map[Pair]community.Message
	MissingRoles map[Pair]bool
	Changes      []community.Change
	Sent         []community.Delivery
	ReadError    error
	// Hooks run without holding the fake's mutex, allowing concurrency tests.
	OnSend   func(community.Delivery) community.Receipt
	OnChange func(community.Change) community.Outcome
}

func New() *Discord {
	return &Discord{Members: map[Pair]community.Member{}, Channels: map[ID]community.Channel{}, Permissions: map[Pair]community.Access{}, Messages: map[Pair]community.Message{}, MissingRoles: map[Pair]bool{}}
}
func (d *Discord) Member(ctx context.Context, g, u ID) (community.Member, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.Members[Pair{g, u}]
	m.Roles = slices.Clone(m.Roles)
	return m, d.ReadError
}
func (d *Discord) Channel(ctx context.Context, id ID) (community.Channel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ch, ok := d.Channels[id]
	if !ok {
		ch = community.Channel{ID: id, Missing: true}
	}
	return ch, d.ReadError
}
func (d *Discord) Access(ctx context.Context, ch, u ID) (community.Access, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.Permissions[Pair{ch, u}], d.ReadError
}
func (d *Discord) Message(ctx context.Context, ch, id ID) (community.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.Messages[Pair{ch, id}], d.ReadError
}
func (d *Discord) RoleExists(ctx context.Context, g, r ID) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.MissingRoles[Pair{g, r}], d.ReadError
}
func (d *Discord) Deliver(ctx context.Context, msg community.Delivery) community.Receipt {
	d.mu.Lock()
	d.Sent = append(d.Sent, msg)
	id := ID(len(d.Sent) + 9000)
	hook := d.OnSend
	d.mu.Unlock()
	if hook != nil {
		return hook(msg)
	}
	return community.Receipt{Outcome: community.Done, ID: id, Snapshot: msg.Kind == "snapshot"}
}
func (d *Discord) ChangeRole(ctx context.Context, op community.Change) community.Outcome {
	d.mu.Lock()
	d.Changes = append(d.Changes, op)
	hook := d.OnChange
	d.mu.Unlock()
	if hook != nil {
		status := hook(op)
		if status != community.Done {
			return status
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	k := Pair{op.Guild, op.User}
	m := d.Members[k]
	if !m.Present || m.Bot || d.MissingRoles[Pair{op.Guild, op.Role}] {
		return community.Failed
	}
	if op.Restore {
		if !slices.Contains(m.Roles, op.Role) {
			m.Roles = append(m.Roles, op.Role)
		}
	} else {
		m.Roles = slices.DeleteFunc(m.Roles, func(id ID) bool { return id == op.Role })
	}
	d.Members[k] = m
	return community.Done
}

var _ community.Platform = (*Discord)(nil)
var _ community.MessageReader = (*Discord)(nil)
