package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/fox"
	"fox-dayi-bot/internal/jobs"
	"fox-dayi-bot/internal/ops"
)

type guildState struct{ active bool }

// The dispatch thread only manages admission. Work is tracked separately so
// shutdown can drain in-flight interactions before the REST client closes.
type service struct {
	alerts       *ops.Hub
	link         ops.Link
	globalSynced bool
	cfg          *config.Config
	app          *fox.App
	api          rest.Rest
	appID        snowflake.ID
	ctx          context.Context
	cancel       context.CancelFunc
	claims       context.Context
	stopClaims   context.CancelFunc
	tasks        *jobs.Runtime
	recoverTasks func() error
	tasksStarted bool
	inventoryID  uint64
	started      bool
	pending      map[snowflake.ID]bool
	checked      map[snowflake.ID]bool
	preflightErr chan error
	mu           sync.Mutex
	stopping     bool
	guilds       map[snowflake.ID]*guildState
	wg           sync.WaitGroup
}

func newService(cfg *config.Config) *service {
	ctx, cancel := context.WithCancel(context.Background())
	claims, stopClaims := context.WithCancel(ctx)
	return &service{cfg: cfg, ctx: ctx, cancel: cancel, claims: claims, stopClaims: stopClaims, guilds: make(map[snowflake.ID]*guildState), preflightErr: make(chan error, 1)}
}

func (s *service) leave(id snowflake.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.guilds, id)
	delete(s.pending, id)
	delete(s.checked, id)
	// Invalidate in-flight registrations as well as active admission. The
	// source is still joined, so re-admit it once its host passes checks again.
	for source := range s.guilds {
		if id != 0 && s.cfg.Guilds[source].Management == id {
			s.guilds[source] = &guildState{}
		}
	}
}

func (s *service) activeGuilds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, state := range s.guilds {
		if state.active && !s.stopping {
			ids = append(ids, id.String())
		}
	}
	return ids
}

// Recovery can change the store (e.g. mark uncertain writes). Perform it
// once, after read-only checks and before command registration or admission.
func (s *service) recoverWorkflows() error {
	rt, err := s.app.StartWorkflows(s.claims)
	if err != nil {
		s.alerts.Emit(ops.Recovery, 0)
		return errors.New("后台任务恢复失败，请核对数据库和通知模板")
	}
	if rt != nil && rt.Broadcast != nil {
		rt.Broadcast.Guilds = s.activeGuilds
		if os.Getenv("FOX_TEST_JOURNAL") == "1" {
			rt.Broadcast.OnRun = func(job int64, kind, status string) {
				slog.Info("广播投递", "job", job, "kind", kind, "status", status)
			}
		}
	}
	if rt != nil && rt.Moderation != nil {
		rt.Moderation.Guilds = s.activeGuilds
	}
	s.tasks = rt
	return nil
}

func (s *service) dispatch(e *events.InteractionCreate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || e.GuildID() == nil {
		return
	}
	state := s.guilds[*e.GuildID()]
	if state == nil || !state.active {
		return
	}
	s.wg.Go(func() {
		defer func() {
			if recover() != nil {
				s.app.Failure(ops.Internal, uint64(*e.GuildID()))
			}
		}()
		label := ""
		if member := e.Member(); member != nil && member.User.ID == s.cfg.Owner && os.Getenv("FOX_TEST_JOURNAL") == "1" {
			label = testAction(e.Interaction)
		}
		ctx, finish := traceInteraction(s.ctx, e.ID().Time(), label)
		err := s.app.Handle(ctx, e)
		finish(err)
		if err != nil {
			s.app.Failure(ops.Interaction, uint64(*e.GuildID()))
		}
	})
}

func (s *service) shutdown(timeout time.Duration) error {
	s.mu.Lock()
	s.stopping = true
	s.stopClaims()
	s.mu.Unlock()
	defer s.cancel()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		s.cancel()
		// Allow guards to record uncertain writes before closing the pool.
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		return errors.New("等待在途操作超时，未确认的结果请人工核对")
	}
}

func (s *service) serve(ctx context.Context, store *catalog.Store, token string, extra ...bot.ConfigOpt) error {
	defer s.cancel()
	failed := make(chan struct{}, 1)
	opts := []bot.ConfigOpt{
		// SDK errors may include request URLs. Log only selected events ourselves.
		bot.WithLogger(slog.New(slog.DiscardHandler)),
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds)),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagRoles)),
		bot.WithMemberChunkingFilter(bot.MemberChunkingFilterNone),
		restOptions(),
		bot.WithGatewayCloseHandler(func(gateway.Gateway, error) {
			select {
			case failed <- struct{}{}:
			default:
			}
		}),
		bot.WithEventListenerFunc(func(e *events.Ready) { s.inventory(e.Guilds) }),
		bot.WithEventListenerFunc(func(e *events.GuildReady) { s.join(e.GuildID) }),
		bot.WithEventListenerFunc(func(e *events.GuildAvailable) { s.join(e.GuildID) }),
		bot.WithEventListenerFunc(func(e *events.GuildJoin) { s.join(e.GuildID) }),
		bot.WithEventListenerFunc(func(e *events.GuildUnavailable) { s.leave(e.GuildID) }),
		bot.WithEventListenerFunc(func(e *events.GuildLeave) { s.leave(e.GuildID) }),
		bot.WithEventListenerFunc(s.dispatch),
	}
	client, err := disgo.New(token, append(opts, extra...)...)
	if err != nil {
		return errors.New("Discord 客户端初始化失败，请检查凭据和网络")
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		client.Close(closeCtx)
	}()
	s.api = client.Rest
	s.appID = client.ApplicationID
	s.app = fox.New(s.cfg, store, s.api, s.appID, func() (string, time.Duration) {
		return client.Gateway.Status().String(), client.Gateway.Latency()
	})
	s.app.PreviewDrafts = os.Getenv("FOX_PREVIEW_DRAFTS") == "1"
	s.app.SetReporter(func(code ops.Code, id uint64) { s.alerts.Emit(code, id) })
	s.recoverTasks = sync.OnceValue(s.recoverWorkflows)
	slog.Info("任务执行开关", "broadcast", s.cfg.Workflows.Broadcast, "moderation", s.cfg.Workflows.Moderation)
	s.app.SetConnectionStats(func() (int, int64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		n := 0
		for _, v := range s.guilds {
			if v.active {
				n++
			}
		}
		return n, s.link.Reconnects.Load()
	})
	openCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = client.OpenGateway(openCtx)
	cancel()
	if err != nil && ctx.Err() == nil {
		err = errors.New("连接 Discord Gateway 失败，请检查应用配置和网络")
	} else {
		err = nil
		sample := time.NewTicker(15 * time.Second)
		defer sample.Stop()
	running:
		for {
			select {
			case <-ctx.Done():
				break running
			case err = <-s.preflightErr:
				break running
			case <-failed:
				err = errors.New("Discord Gateway 连接中断且无法恢复")
				break running
			case at := <-sample.C:
				s.link.Sample(s.alerts, at, client.Gateway.Status() == gateway.StatusReady)
			}
		}
	}
	if shutdownErr := s.shutdown(12 * time.Second); shutdownErr != nil {
		return shutdownErr
	}
	if err == nil {
		s.alerts.Emit(ops.Stopped, 0)
	}
	return err
}
