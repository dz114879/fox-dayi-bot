package ops

import (
	"fmt"
	"runtime/debug"
	"strings"
	"time"
)

var Beijing = time.FixedZone("UTC+8", 8*3600)

const Unknown = "不可用"

var (
	Version = "2.1.0"
	Commit  = "未记录"
	Source  string
	Built   = "未记录"
)

func value(s string) string {
	if strings.TrimSpace(s) == "" {
		return Unknown
	}
	return s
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
