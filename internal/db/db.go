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
		"_pragma": {"busy_timeout(120000)", "journal_mode(WAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"},
	}.Encode()

	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// 不设 MaxOpenConns(1)：代码库存在「rows 迭代中再查库」的读取模式（如导出循环内逐行查 PR），
	// 单连接会自死锁造成全局 DB 排队、登录卡死（2026-10-20 生产实证）。
	// 写竞争（SQLITE_BUSY）改靠 busy_timeout 放大到 120s 吸收（原 30s 在高 CPU 调度挤压下不足）。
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
