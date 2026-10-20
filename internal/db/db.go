// Package db 打开 SQLite（modernc 纯 Go 驱动）并执行内嵌建表脚本。
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

// Open 打开数据库：建好目录、开 WAL/外键/busy_timeout，执行 schema，再跑版本化迁移。
// preMigrateBackupDir 为迁移前快照目录（一般传 cfg.Server.BackupDir）；为空则跳过快照。
func Open(dbPath, preMigrateBackupDir string) (*sql.DB, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建数据目录失败: %w", err)
		}
	}
	// modernc.org/sqlite 通过 _pragma 连接参数设置每条连接的 PRAGMA。
	// _txlock=immediate：显式事务一律 BEGIN IMMEDIATE——在 BEGIN 就抢写锁，
	// busy_timeout 才会生效；否则「先读后写」的延迟事务升级时撞 SNAPSHOT 冲突，
	// 直接报 SQLITE_BUSY 不重试（生产并发同步曾因此每 3 天约 1750 次批次入库失败）。
	dsn := "file:" + dbPath + "?" + url.Values{
		"_pragma": {"busy_timeout(30000)", "journal_mode(WAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"},
	}.Encode()

	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// 单连接串行化：SQLite 写锁只会在「进程内多条连接并发写」时竞争，
	// busy_timeout 到期即报 database is locked (5)（生产 2026-10-20 同步+AI 并组+API 多写者并发，
	// 高 CPU 调度挤压下单个写事务排队超 30s，一天 32 次入库失败）。
	// MaxOpenConns(1) 后进程内不存在连接间锁竞争，SQLITE_BUSY 从根上消除（外部进程锁仍靠 busy_timeout 等）。
	// 已全量核查无「事务内再取池连接」的嵌套访问（嵌套在单连接下会死锁），读写吞吐对本系统规模足够。
	d.SetMaxOpenConns(1)
	if err := d.Ping(); err != nil {
		d.Close()
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}
	if _, err := d.Exec(schemaSQL); err != nil {
		d.Close()
		return nil, fmt.Errorf("执行建表脚本失败: %w", err)
	}
	if err := runMigrations(context.Background(), d, preMigrateBackupDir); err != nil {
		d.Close()
		return nil, fmt.Errorf("迁移失败: %w", err)
	}
	return d, nil
}
