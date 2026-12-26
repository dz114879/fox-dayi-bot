package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/discordapi"
	"fox-dayi-bot/internal/fox"
	"fox-dayi-bot/internal/ops"
)

// READY includes guilds whose GUILD_CREATE is still pending. Check every
// joined, configured guild before enabling ANY writes, including global
// cleanup, guild departures and the durable queue. Never block the gateway
// listener on REST: join() queues availability events while checked is nil.
func (s *service) inventory(list []discord.UnavailableGuild) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || len(s.cfg.Guilds) == 0 {
		return
	}
	// Even a malformed READY invalidates the previous session's admission.
	s.inventoryID++
	generation := s.inventoryID
	s.pending, s.checked = nil, nil
	clear(s.guilds)
	if list == nil {
		return
	}
	seen := map[snowflake.ID]bool{}
	for _, g := range list {
		if g.ID == 0 {
			return
		}
		seen[g.ID] = true
	}
	// Keep the READY snapshot immutable for REST checks, but let leave()
	// revoke membership during the pass, before admission is published.
	s.pending = maps.Clone(seen)
	s.wg.Go(func() {
		for _, id := range slices.Sorted(maps.Keys(s.cfg.Guilds)) {
			if !seen[id] {
				s.alerts.Emit(ops.Missing, uint64(id))
				continue
			}
			host, _ := s.cfg.Management(id)
			if !seen[host] || !s.validReferences(id) {
				if host != 0 && !seen[host] {
					s.alerts.Emit(ops.Missing, uint64(host))
				}
				s.mu.Lock()
				if generation == s.inventoryID {
					s.failPermissionsLocked(id)
				}
				s.mu.Unlock()
				return
			}
		}
		if s.recoverTasks != nil {
			s.mu.Lock()
			current := generation == s.inventoryID && !s.stopping
			s.mu.Unlock()
			if !current {
				return
			}
			if err := s.recoverTasks(); err != nil {
				s.mu.Lock()
				s.failPreflightLocked(err)
				s.mu.Unlock()
				return
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if generation != s.inventoryID || s.stopping {
			return
		}
		s.checked, s.pending = s.pending, nil
		if !s.started {
			s.started = true
			s.alerts.Emit(ops.Started, 0)
		}
		s.syncGlobalLocked(generation)
		for id, state := range s.guilds {
			s.syncGuildLocked(id, state)
		}
	})
}

func (s *service) validReferences(id snowflake.ID) bool {
	g := s.cfg.Guilds[id]
	if len(g.Roles)+len(g.Remove)+len(g.Logs) == 0 && g.Vote == 0 {
		return true
	}
	return checkGuild(s.claims, discordapi.Reader{API: s.api}, id, s.appID, g)
}

func (s *service) failPermissionsLocked(id snowflake.ID) {
	s.alerts.Emit(ops.Permission, uint64(id))
	s.failPreflightLocked(errors.New("服务器身份组或频道权限核对失败，请检查配置和连接"))
}

func (s *service) failPreflightLocked(err error) {
	if s.stopping {
		return
	}
	s.stopping = true
	s.stopClaims()
	s.preflightErr <- err
}

func (s *service) syncGlobalLocked(generation uint64) {
	if !s.cfg.Enforce || s.globalSynced {
		return
	}
	s.wg.Go(func() {
		s.mu.Lock()
		if generation != s.inventoryID || s.stopping || s.globalSynced {
			s.mu.Unlock()
			return
		}
		s.globalSynced = true
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(s.claims, 30*time.Second)
		defer cancel()
		result, err := s.api.SetGlobalCommands(s.appID, []discord.ApplicationCommandCreate{}, rest.WithCtx(ctx))
		if err != nil || len(result) != 0 {
			s.alerts.Emit(ops.Registration, 0)
			s.mu.Lock()
			s.globalSynced = false
			s.mu.Unlock()
		}
	})
}
func (s *service) current(id snowflake.ID, state *guildState) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.guilds[id] == state && !s.stopping
}
func (s *service) register(ctx context.Context, id snowflake.ID, state *guildState) bool {
	commands := fox.Commands()
	if s.cfg.Enforce {
		if !s.current(id, state) {
			return false
		}
		actual, err := s.api.SetGuildCommands(s.appID, id, commands, rest.WithCtx(ctx))
		if err != nil || len(actual) != len(commands) {
			return false
		}
		for _, cmd := range commands {
			found := false
			for _, a := range actual {
				if a != nil && a.Name() == cmd.CommandName() && a.Type() == cmd.Type() {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	for _, cmd := range commands {
		if !s.current(id, state) {
			return false
		}
		out, err := s.api.CreateGuildCommand(s.appID, id, cmd, rest.WithCtx(ctx))
		if err != nil || out == nil || out.Name() != cmd.CommandName() {
			slog.Error("本服命令注册未完成", "guild", id.String(), "command", cmd.CommandName())
			return false
		}
	}
	return true
}
func (s *service) join(id snowflake.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == 0 || s.inventoryID == 0 || s.stopping || s.guilds[id] != nil {
		return
	}
	state := &guildState{}
	s.guilds[id] = state
	if s.checked != nil {
		s.syncGuildLocked(id, state)
	}
}

// A guild that joined after READY can unblock sources waiting for its channels.
func (s *service) checkJoined(id snowflake.ID, state *guildState) bool {
	valid := s.validReferences(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guilds[id] != state || s.stopping {
		return false
	}
	if !valid {
		s.failPermissionsLocked(id)
		return false
	}
	s.checked[id] = true
	for source, joined := range s.guilds {
		if s.cfg.Guilds[source].Management == id {
			s.syncGuildLocked(source, joined)
		}
	}
	return true
}

func (s *service) syncGuildLocked(id snowflake.ID, state *guildState) {
	if _, allowed := s.cfg.Guilds[id]; !allowed {
		s.alerts.Emit(ops.Unlisted, uint64(id))
		if s.cfg.Enforce {
			s.wg.Go(func() {
				ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
				defer cancel()
				if !s.current(id, state) {
					return
				}
				if err := s.api.LeaveGuild(id, rest.WithCtx(ctx)); err != nil {
					s.alerts.Emit(ops.Residency, uint64(id))
					s.mu.Lock()
					if s.guilds[id] == state {
						delete(s.guilds, id)
					}
					s.mu.Unlock()
				} else {
					slog.Info("已退出未授权服务器", "guild", id.String())
				}
			})
		}
		return
	}
	if host := s.cfg.Guilds[id].Management; host != 0 && !s.checked[host] {
		return // checkJoined resumes this guild when its host is available.
	}
	checked := s.checked[id]
	s.wg.Go(func() {
		if !checked && !s.checkJoined(id, state) {
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
		defer cancel()
		ok := s.register(ctx, id, state)
		var deadlineErr error
		if ok && s.current(id, state) {
			deadlineErr = s.skipMissed(s.claims, id, time.Now())
		}
		s.mu.Lock()
		if s.guilds[id] != state || s.stopping {
			s.mu.Unlock()
			return
		}
		if !ok {
			delete(s.guilds, id)
			s.mu.Unlock()
			s.alerts.Emit(ops.Registration, uint64(id))
			return
		}
		if deadlineErr != nil {
			s.alerts.Emit(ops.Recovery, uint64(id))
			s.failPreflightLocked(errors.New("核对离线期间到期的任务失败"))
			s.mu.Unlock()
			return
		}
		state.active = true
		s.wakeTasksLocked()
		s.mu.Unlock()
		slog.Info("本服命令已就绪", "guild", id.String())
	})
}

func (s *service) skipMissed(ctx context.Context, id snowflake.ID, now time.Time) error {
	if s.tasks == nil {
		return nil
	}
	if b := s.tasks.Broadcast; b != nil {
		if err := b.SkipMissed(ctx, id, now); err != nil {
			return err
		}
	}
	if m := s.tasks.Moderation; m != nil {
		return m.SkipMissed(ctx, id, now)
	}
	return nil
}

// Do not wait on unavailable or absent guilds. Their persisted work remains
// filtered until their own registration succeeds, then recalculate the timer.
func (s *service) wakeTasksLocked() {
	if s.tasks == nil {
		return
	}
	if !s.tasksStarted {
		s.tasksStarted = true
		s.wg.Go(func() { s.tasks.RunUntil(s.claims, s.ctx) })
		return
	}
	if s.tasks.Broadcast != nil {
		s.tasks.Broadcast.Wake()
	}
	if s.tasks.Moderation != nil {
		s.tasks.Moderation.Wake()
		s.tasks.Moderation.WakeQueue()
	}
}
