package storage

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"

	"modernc.org/sqlite"
)

var ErrInUse = errors.New("已有 Fox 进程独占该数据库，请先停止原实例")

// The lock lives as long as the pool (not an individual SQLite connection).
// database/sql calls Connector.Close on DB.Close, including failed startup.
// Linux flock is independent of SQLite's byte-range transaction locks.
type lockedConnector struct {
	file   *os.File
	dsn    string
	driver sqlite.Driver
}

func (c *lockedConnector) Driver() driver.Driver { return &c.driver }
func (c *lockedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.driver.Open(c.dsn)
}
func (c *lockedConnector) Close() error { return c.file.Close() }
