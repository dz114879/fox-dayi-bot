package storage

import (
	"errors"
	"os"
	"syscall"
)

// Lock the file itself so aliases and hard links cannot start a second worker.
func lockDatabase(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrInUse
		}
		return errors.New("单实例锁获取失败，请检查本地 SQLite 所在文件系统")
	}
	return nil
}
