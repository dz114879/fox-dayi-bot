// Package storage owns the single, versioned Fox database. All network calls
// happen outside its transactions.
package storage

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

//go:embed 001.sql
var schema string

//go:embed 002.sql
var operations string

//go:embed 003.sql
var recovery string

//go:embed 004.sql
var management string

//go:embed 005.sql
var weighting string

//go:embed 006.sql
var notices string

//go:embed 007.sql
var noticeAudit string

const (
	applicationID = 0x464F5832
	schemaVersion = 7
)

// ReadOnly verifies the current schema markers without opening an upgrade
// transaction. The migration auditor must never upgrade its input as a side effect.
func ReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, errors.New("离线核对路径无效")
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(ON)&_pragma=trusted_schema(OFF)&_pragma=busy_timeout(3000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, errors.New("无法只读打开数据库")
	}
	db.SetMaxOpenConns(1)
	var app, version int
	if db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app) != nil ||
		db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version) != nil || app != applicationID || version != schemaVersion {
		db.Close()
		return nil, errors.New("请提供当前结构版本的独立数据库")
	}
	return db, nil
}

func Open(ctx context.Context, path string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, errors.New("SQLite 路径无效")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, errors.New("无法建立 SQLite 数据目录")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("无法读写 SQLite 文件")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("SQLite 路径需要指向普通文件")
	}
	if err := lockDatabase(f); err != nil {
		f.Close()
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=foreign_keys(ON)&_txlock=immediate&_pragma=busy_timeout(3000)&_pragma=trusted_schema(OFF)"}
	db := sql.OpenDB(&lockedConnector{file: f, dsn: uri.String()})
	// Small local database. One connection serializes changes and avoids holding
	// SQLite locks while making any external requests.
	db.SetMaxOpenConns(1)
	if err := initialize(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func initialize(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("SQLite 无法开始事务，请检查文件权限和锁")
	}
	defer tx.Rollback()
	var app, version, objects int
	if tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app) != nil ||
		tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version) != nil ||
		tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects) != nil {
		return errors.New("无法读取 SQLite 元数据")
	}
	if objects == 0 && app == 0 && version == 0 {
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return errors.New("无法初始化 Fox 数据表")
		}
		version = 1
		app = applicationID
	}
	if app != applicationID || version < 1 || version > schemaVersion {
		return fmt.Errorf("SQLite 文件归属或版本不兼容（需要 Fox v2 数据库，结构版本 %d）", schemaVersion)
	}
	// Check the expected columns and write access without changing any records.
	if _, err = tx.ExecContext(ctx, `UPDATE hosts SET host=host,verdict=verdict,name=name,note=note,revision=revision WHERE 0;
 UPDATE host_audit SET id=id,at_utc=at_utc,actor=actor,guild=guild,action=action,host=host,before_json=before_json,after_json=after_json WHERE 0;`); err != nil {
		return errors.New("SQLite 表结构或写入权限异常")
	}
	if version == 1 {
		if _, err = tx.ExecContext(ctx, operations); err != nil {
			return errors.New("SQLite 第二版结构创建失败，事务已撤销")
		}
	}
	if version < 3 {
		if _, err = tx.ExecContext(ctx, recovery); err != nil {
			return errors.New("SQLite 第三版结构创建失败，事务已撤销")
		}
	}
	if version < 4 {
		if _, err = tx.ExecContext(ctx, management); err != nil {
			return errors.New("SQLite 第四版结构创建失败，事务已撤销")
		}
	}
	if version < 5 {
		if _, err = tx.ExecContext(ctx, weighting); err != nil {
			return errors.New("SQLite 计次升级失败，事务已撤销")
		}
	}
	if version < 6 {
		if _, err = tx.ExecContext(ctx, notices); err != nil {
			return errors.New("SQLite 文案升级失败，事务已撤销")
		}
	}
	if version < 7 {
		if _, err = tx.ExecContext(ctx, noticeAudit); err != nil {
			return errors.New("SQLite 文案审计升级失败，事务已撤销")
		}
	}
	for _, q := range []string{
		"SELECT revision,actor,guild,at_ms,action,object,summary,management_guild,payload FROM notice_audit",
		"SELECT id,revision,document FROM notice_settings",
		"SELECT id,revision,due_ms,author,status FROM broadcasts",
		"SELECT guild,channel FROM broadcast_allow",
		"SELECT id,status,job FROM broadcast_runs",
		"SELECT id,user_id,actor,serial,phase,effective,scopes,due_ms,management_guild,weight,notice FROM cases",
		"SELECT user_id,case_id FROM target_locks",
		"SELECT case_id,op,role_id,state FROM role_actions",
		"SELECT case_id,op,summary FROM case_results",
		"SELECT case_id,card,snapshot FROM evidence",
		"SELECT id,case_id,actor FROM case_audit",
		"SELECT case_id,state FROM votes",
		"SELECT case_id,user_id FROM ballots",
		"SELECT scope,kind,target,state,remote_id,updated_ms,detail FROM deliveries",
		"SELECT day,kind,amount FROM daily_operations",
	} {
		rows, err := tx.QueryContext(ctx, q+" LIMIT 0")
		if err != nil {
			return errors.New("SQLite 业务表不完整")
		}
		if err = rows.Close(); err != nil {
			return errors.New("SQLite 业务表校验异常")
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("SQLite 启动事务提交失败")
	}
	return nil
}

// Write commits only when every predicate and audit write has succeeded.
func Write(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

var ErrChanged = errors.New("操作状态已变化，请刷新")

func One(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrChanged
	}
	return nil
}
