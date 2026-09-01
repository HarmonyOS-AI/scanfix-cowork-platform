// Package backup 定时/手动备份：SQLite 在线快照(VACUUM INTO)，保留最近 N 份。
// （xlsx 全量导出与 uploads 打包随业务迭代按需恢复。）
package backup

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Service 备份服务。
type Service struct {
	db       *sql.DB
	dir      string
	keep     int
	interval time.Duration
}

// New 创建备份服务。
func New(db *sql.DB, dir string, keep int, interval time.Duration) *Service {
	return &Service{db: db, dir: dir, keep: keep, interval: interval}
}

// FileInfo 备份文件信息。
type FileInfo struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"` // Unix 秒时间戳
}

// RunOnce 执行一次备份，返回生成的 .db 文件名。
func (s *Service) RunOnce(ctx context.Context) (dbName string, err error) {
	if err = os.MkdirAll(s.dir, 0o755); err != nil {
		return "", err
	}
	ts := time.Now().Format("20060102-150405")
	dbName = "app-" + ts + ".db"
	dbPath := filepath.Join(s.dir, dbName)
	if _, err = s.db.ExecContext(ctx, `VACUUM INTO ?`, dbPath); err != nil {
		return "", fmt.Errorf("VACUUM INTO 失败: %w", err)
	}
	s.prune()
	return dbName, nil
}

// Start 启动定时备份 goroutine。
func (s *Service) Start(ctx context.Context) {
	if s.interval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if dbn, err := s.RunOnce(ctx); err != nil {
					slog.Error("定时备份失败", "err", err.Error())
				} else {
					slog.Info("定时备份完成", "db", dbn)
				}
			}
		}
	}()
}

// List 列出备份文件（按名倒序，新在前）。
func (s *Service) List() ([]FileInfo, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []FileInfo{}, nil
		}
		return nil, err
	}
	out := []FileInfo{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, FileInfo{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime().Unix()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

// Path 校验并返回某备份文件的安全绝对路径（防目录穿越）。
func (s *Service) Path(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("非法文件名")
	}
	p := filepath.Join(s.dir, name)
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return p, nil
}

// prune 每个 app-*.db 保留最近 keep 份。
func (s *Service) prune() {
	if s.keep <= 0 {
		return
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "app-") && strings.HasSuffix(n, ".db") {
			names = append(names, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for i := s.keep; i < len(names); i++ {
		_ = os.Remove(filepath.Join(s.dir, names[i]))
	}
}
