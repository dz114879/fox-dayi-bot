//go:build !linux

package storage

import (
	"errors"
	"os"
)

func lockDatabase(*os.File) error {
	return errors.New("此版本的 SQLite 单实例保护需要 Linux 环境")
}
