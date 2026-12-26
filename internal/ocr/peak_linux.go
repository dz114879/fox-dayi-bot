package ocr

import (
	"os/exec"
	"syscall"
)

func peak(cmd *exec.Cmd) int64 {
	if cmd.ProcessState != nil {
		if usage, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
			return usage.Maxrss
		}
	}
	return 0
}
