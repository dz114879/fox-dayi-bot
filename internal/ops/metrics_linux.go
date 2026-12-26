package ops

import (
	"fmt"
	"path/filepath"
	"syscall"
	"time"
)

func cpu(up time.Duration) string {
	var r syscall.Rusage
	if up < time.Second || syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return Unknown
	}
	return fmt.Sprintf("%.2f%%", 100*float64(r.Utime.Nano()+r.Stime.Nano())/float64(up))
}
func disk(path string) string {
	var f syscall.Statfs_t
	if path == "" || syscall.Statfs(filepath.Dir(path), &f) != nil {
		return Unknown
	}
	return human(int64(f.Blocks-f.Bfree)*int64(f.Bsize)) + " / " + human(int64(f.Blocks)*int64(f.Bsize))
}
