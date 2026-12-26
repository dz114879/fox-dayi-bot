package ops

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const Unknown = "不可用"

var (
	Version = "2.0-integration.3"
	Commit  = "未记录"
	Source  string
	Built   = "未记录"
)

type Meter struct {
	mu                 sync.Mutex
	day                string
	commands, failures int64
}

var Beijing = time.FixedZone("UTC+8", 8*3600)

func (m *Meter) Count(at time.Time, commands, failures int64) (int64, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	day := at.In(Beijing).Format("2006-01-02")
	if m.day != day {
		m.day = day
		m.commands = 0
		m.failures = 0
	}
	m.commands += commands
	m.failures += failures
	return m.commands, m.failures
}

type Status struct {
	Start, Now                   time.Time
	Gateway                      string
	Latency                      time.Duration
	Guilds, Configured, Commands int
	Reconnects, Today, Errors    int64
	DB                           *sql.DB
	Database, OCR, Workflows     string
}

func value(s string) string {
	if strings.TrimSpace(s) == "" {
		return Unknown
	}
	return s
}
func human(n int64) string {
	if n < 0 {
		return Unknown
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
}
func content(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
func field(s, prefix string) string {
	for _, l := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return strings.Trim(strings.TrimSpace(v), "\"")
		}
	}
	return ""
}
func kb(path, key string) int64 {
	words := strings.Fields(field(content(path), key))
	if len(words) != 2 || words[1] != "kB" {
		return -1
	}
	v, err := strconv.ParseInt(words[0], 10, 64)
	if err != nil || v < 0 {
		return -1
	}
	return v * 1024
}
func Overview(s Status) string {
	delay := "等待首次心跳"
	if s.Latency > 0 {
		delay = fmt.Sprintf("%d ms", s.Latency.Milliseconds())
	}
	uptime := s.Now.Sub(s.Start)
	loads := strings.Fields(content("/proc/loadavg"))
	load := Unknown
	if len(loads) >= 3 {
		load = strings.Join(loads[:3], " / ")
	}
	return fmt.Sprintf("**Fox 在线**\n运行时长 · %s\nGateway · %s　延迟 · %s\n进程 RSS · %s\n进程 CPU · %s（启动以来平均，单核为 100%%）\n宿主负载 · %s（1 / 5 / 15 分钟）", uptime.Truncate(time.Second), value(s.Gateway), delay, human(kb("/proc/self/status", "VmRSS:")), cpu(uptime), load)
}
func System(s Status) string {
	release := value(field(content("/etc/os-release"), "PRETTY_NAME="))
	model := field(content("/proc/cpuinfo"), "model name")
	if _, v, ok := strings.Cut(model, ":"); ok {
		model = strings.TrimSpace(v)
	}
	up := Unknown
	if fields := strings.Fields(content("/proc/uptime")); len(fields) > 0 {
		if n, err := strconv.ParseFloat(fields[0], 64); err == nil {
			up = (time.Duration(n) * time.Second).String()
		}
	}
	total := kb("/proc/meminfo", "MemTotal:")
	free := kb("/proc/meminfo", "MemAvailable:")
	used := int64(-1)
	if total > 0 && free >= 0 {
		used = total - free
	}
	quota := Unknown
	if q := content("/sys/fs/cgroup/memory.max"); q == "max" {
		quota = "无限额"
	} else if n, err := strconv.ParseInt(q, 10, 64); err == nil {
		quota = human(n)
	}
	cpuMax := Unknown
	if fields := strings.Fields(content("/sys/fs/cgroup/cpu.max")); len(fields) == 2 {
		if fields[0] == "max" {
			cpuMax = "无限额"
		} else {
			a, err := strconv.ParseFloat(fields[0], 64)
			b, e := strconv.ParseFloat(fields[1], 64)
			if err == nil && e == nil && b > 0 {
				cpuMax = fmt.Sprintf("%.2f 核", a/b)
			}
		}
	}
	deploy := "独立进程"
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		deploy = "容器（Podman）"
	} else if _, err := os.Stat("/.dockerenv"); err == nil {
		deploy = "容器"
	} else if os.Getenv("INVOCATION_ID") != "" {
		deploy = "systemd"
	}
	return fmt.Sprintf("**系统环境**\n%s · %s · %s/%s\nCPU · %s · 可见 %d 核\n宿主内存（已用 / 总计）· %s / %s\n数据盘（已用 / 总计）· %s\ncgroup 限额 · CPU %s · 内存 %s\n时区 · %s　主机在线 · %s\n部署方式 · %s", release, value(content("/proc/sys/kernel/osrelease")), runtime.GOOS, runtime.GOARCH, value(model), runtime.NumCPU(), human(used), human(total), disk(s.Database), cpuMax, quota, s.Now.Format("MST -0700"), up, deploy)
}
func BuildDetails() string {
	commit := Commit
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && commit == "未记录" {
				commit = setting.Value
			}
		}
	}
	out := fmt.Sprintf("版本 · %s　提交 · %s\n构建 · %s", Version, value(commit), value(Built))
	if Source != "" {
		out += "\n源码 SHA-256 · " + Source
	}
	return out
}

func Runtime(s Status) string {
	fd := Unknown
	if files, err := os.ReadDir("/proc/self/fd"); err == nil {
		fd = strconv.Itoa(len(files))
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return fmt.Sprintf("**运行时**\n%s\n%s · %s · PID %d\n峰值 RSS · %s　Go 堆 · %s\nGoroutine · %d　GOMAXPROCS · %d\nGC · %d 次　累计暂停 · %s\n文件描述符 · %s　Gateway 重连 · %d", BuildDetails(), runtime.Version(), runtime.Compiler, os.Getpid(), human(kb("/proc/self/status", "VmHWM:")), human(int64(m.HeapAlloc)), runtime.NumGoroutine(), runtime.GOMAXPROCS(0), m.NumGC, time.Duration(m.PauseTotalNs), fd, s.Reconnects)
}
func Business(ctx context.Context, s Status) string {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	q := func(query string, args ...any) string {
		var v string
		if s.DB == nil || s.DB.QueryRowContext(ctx, query, args...).Scan(&v) != nil {
			return Unknown
		}
		return v
	}
	start := s.Now.In(Beijing)
	midnight := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, Beijing).UnixMilli()
	next := Unknown
	var at sql.NullInt64
	if s.DB != nil && s.DB.QueryRowContext(ctx, "SELECT min(due_ms) FROM (SELECT due_ms FROM broadcasts WHERE status='active' UNION ALL SELECT due_ms FROM cases WHERE phase='waiting')").Scan(&at) == nil {
		next = "无计划任务"
		if at.Valid {
			next = time.UnixMilli(at.Int64).In(Beijing).Format("2006-01-02 15:04:05 +08:00")
		}
	}
	size := Unknown
	if f, err := os.Stat(s.Database); err == nil && f.Mode().IsRegular() {
		size = fmt.Sprintf("%d KiB", (f.Size()+1023)/1024)
	}
	tomorrow := start.AddDate(0, 0, 1)
	end := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 0, 0, 0, 0, Beijing).UnixMilli()
	return fmt.Sprintf("**业务统计**\n就绪 / 配置服务器 · %d / %d　命令 · %d\nSQLite · %s · %s\nAPI 名单 · %s　处罚记录 · %s　待核实项 · %s\nOCR · %s\n%s\n活动广播 · %s　预约 · %s　待决投票 · %s\n下次执行 · %s\n待发 · %s　投递结果待核对 · %s\n今日广播执行 · %s　新增处罚记录 · %s\n%s",
		s.Guilds, s.Configured, s.Commands, q("SELECT sqlite_version()"), size,
		q("SELECT count(*) FROM hosts"), q("SELECT count(*) FROM cases"), q("SELECT count(*) FROM role_actions WHERE state='unknown'"),
		value(s.OCR), value(s.Workflows), q("SELECT count(*) FROM broadcasts WHERE status='active'"), q("SELECT count(*) FROM cases WHERE phase='waiting'"), q("SELECT count(*) FROM votes WHERE state='pending'"), next,
		q("SELECT count(*) FROM deliveries WHERE state='queued'"), q("SELECT count(*) FROM deliveries WHERE state='unknown'"),
		q("SELECT count(*) FROM broadcast_runs WHERE started_ms>=? AND started_ms<?", midnight, end),
		q("SELECT count(*) FROM cases WHERE created_ms>=? AND created_ms<? AND source='local'", midnight, end), activity(ctx, s))
}
