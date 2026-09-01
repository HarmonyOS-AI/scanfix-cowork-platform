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
	// modernc.org/sqlite 通过 _pragma 连接参数设置每条连接的 PRAGMA
	dsn := "file:" + dbPath + "?" + url.Values{
		"_pragma": {"busy_timeout(30000)", "journal_mode(WAL)", "foreign_keys(1)"},
	}.Encode()

	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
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
