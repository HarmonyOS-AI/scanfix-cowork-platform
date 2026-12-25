// Package backup 定时/手动备份：SQLite 在线快照(VACUUM INTO)，保留最近 N 份。
// （xlsx 全量导出与 uploads 打包随业务迭代按需恢复。）
package backup

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Service 备份服务。
type Service struct {
	db           *sql.DB
	dir          string
	archiveDir   string // 审计按月归档源目录（非空时每次 RunOnce 顺带镜像到 dir/audit-archive/）
	keep         int
	interval     time.Duration
	mu           sync.Mutex    // 串行化手动/定时/补跑备份，防同秒文件名冲突
	CatchupDelay time.Duration // 启动后首次备份检查延迟（避开启动同步高峰），默认 2 分钟；测试可改小
}

// SetArchiveSourceDir 设置审计按月归档源目录（独立于主库 VACUUM INTO 备份；空串不镜像）。
func (s *Service) SetArchiveSourceDir(dir string) { s.archiveDir = dir }

// New 创建备份服务。
func New(db *sql.DB, dir string, keep int, interval time.Duration) *Service {
	return &Service{db: db, dir: dir, keep: keep, interval: interval, CatchupDelay: 2 * time.Minute}
}

// FileInfo 备份文件信息。
type FileInfo struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"` // Unix 秒时间戳
}

// appFileRe 严格常规备份文件名；临时文件、非标准残留与 premigrate-* 均不算常规备份。
var appFileRe = regexp.MustCompile(`^app-\d{8}-\d{6}\.db$`)

// backupRetryInterval 备份失败后重试间隔（不空等满 24h 周期）。
const backupRetryInterval = 15 * time.Minute

// RunOnce 执行一次备份，返回生成的 .db 文件名。
// 先写同文件系统临时目录、VACUUM INTO 成功后原子 Rename 落位：进程中断或失败只留临时目录并被清理，
// 不会以 app-*.db 名义留下半成品抑制后续补备或被 List 当成可用快照下载。
func (s *Service) RunOnce(ctx context.Context) (dbName string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = os.MkdirAll(s.dir, 0o755); err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp(s.dir, ".tmp-backup-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	ts := time.Now().Format("20060102-150405")
	dbName = "app-" + ts + ".db"
	tmpPath := filepath.Join(tmpDir, dbName)
	if _, err = s.db.ExecContext(ctx, `VACUUM INTO ?`, tmpPath); err != nil {
		return "", fmt.Errorf("VACUUM INTO 失败: %w", err)
	}
	if err = os.Rename(tmpPath, filepath.Join(s.dir, dbName)); err != nil {
		return "", fmt.Errorf("备份落位改名失败: %w", err)
	}
	s.prune()
	if s.archiveDir != "" {
		if err := s.mirrorAuditArchives(ctx); err != nil {
			// 主库快照已完成落位：归档镜像失败只记错误不掩盖主库备份成功结果，下次定时/手动备份会重试
			slog.Error("审计归档目录镜像备份失败（主库快照已正常完成）", "dir", s.archiveDir, "err", err.Error())
		}
	}
	return dbName, nil
}

// mirrorAuditArchives 把审计归档目录的 audit-YYYY-MM.db 以只读连接 VACUUM INTO 一致性快照镜像到
// <备份目录>/audit-archive/：每个文件先写临时目录再原子 Rename（归档后台追加写 WAL 时也能拿到一致快照）；
// 子目录名不带 .db 后缀，List 跳过目录、prune 与外部清理脚本（只清 app-*.db/premigrate-*.db）均不会触碰。
func (s *Service) mirrorAuditArchives(ctx context.Context) error {
	entries, err := os.ReadDir(s.archiveDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	re := regexp.MustCompile(`^audit-\d{4}-\d{2}\.db$`)
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() && re.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return nil
	}
	dstDir := filepath.Join(s.dir, "audit-archive")
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dstDir, 0o700)
	tmpDir, err := os.MkdirTemp(s.dir, ".tmp-aa-mirror-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	// names 由 ReadDir 升序给出，倒序遍历使活跃当月优先；单个月份失败不阻塞其余月份，最后汇总报错
	var errs []string
	mirrored := 0
	for i := len(names) - 1; i >= 0; i-- {
		name := names[i]
		srcPath, err := filepath.Abs(filepath.Join(s.archiveDir, name))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(srcPath)}
		u.RawQuery = "mode=ro&_pragma=busy_timeout(5000)"
		srcDB, err := sql.Open("sqlite", u.String())
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		tmpOut := filepath.Join(tmpDir, name)
		_, vErr := srcDB.ExecContext(ctx, `VACUUM INTO ?`, tmpOut)
		srcDB.Close()
		if vErr != nil {
			errs = append(errs, fmt.Sprintf("%s VACUUM INTO: %v", name, vErr))
			continue
		}
		// 先收紧权限再原子落位，避免目标文件短暂处于 umask 默认权限
		if err := os.Chmod(tmpOut, 0o600); err != nil {
			errs = append(errs, fmt.Sprintf("%s chmod: %v", name, err))
			continue
		}
		if err := os.Rename(tmpOut, filepath.Join(dstDir, name)); err != nil {
			errs = append(errs, fmt.Sprintf("%s rename: %v", name, err))
			continue
		}
		mirrored++
	}
	slog.Info("审计归档备份镜像完成", "files", mirrored, "failed", len(errs), "dir", dstDir)
	if len(errs) > 0 {
		return fmt.Errorf("部分归档镜像失败（成功 %d 个）: %s", mirrored, strings.Join(errs, "; "))
	}
	return nil
}

// Start 启动定时备份 goroutine。单 timer 循环：启动先延迟 CatchupDelay 避开启动高峰，
// 之后按最新常规备份 mtime + interval 计算下次到期点（未到期精确等待剩余时长，不随重启漂移）；
// 超期/缺失立即补跑，成功后间隔 interval 再跑，失败 15 分钟后重试。这样即使 24h 内频繁重启也不会备份断档。
func (s *Service) Start(ctx context.Context) {
	if s.interval <= 0 {
		return
	}
	delay := s.CatchupDelay
	if delay < 0 {
		delay = 0
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			now := time.Now()
			latest := s.latestAppModTime()
			var wait time.Duration
			if !latest.IsZero() && now.Sub(latest) < s.interval {
				wait = s.interval - now.Sub(latest)
			} else {
				if dbn, err := s.RunOnce(ctx); err != nil {
					slog.Error("定时备份失败", "err", err.Error())
					wait = backupRetryInterval
				} else {
					slog.Info("定时备份完成", "db", dbn)
					wait = s.interval
				}
			}
			timer.Reset(wait)
		}
	}()
}

// latestAppModTime 最新有效常规 app-*.db（严格文件名且非空）的 mtime；premigrate-* 迁移快照不计入。
func (s *Service) latestAppModTime() time.Time {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return time.Time{}
	}
	var latest time.Time
	for _, e := range entries {
		if e.IsDir() || !appFileRe.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err == nil && info.Size() > 0 && info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest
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

// premigrateKeep 迁移前快照（premigrate- 前缀）保留份数，与 app- 的 keep 独立计数。
// 此前 prune 只收 app- 前缀，premigrate- 每加一个迁移多留一份整库快照永不裁剪（实测 31 份 1.9GB）。
const premigrateKeep = 5

// prune app-*.db 保留最近 keep 份；premigrate-*.db（迁移前快照）独立保留最近 premigrateKeep 份。
// keep<=0（备份关停）时 app- 不裁剪，premigrate- 仍按固定份数裁剪（其膨胀与定时备份开关无关）。
func (s *Service) prune() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	var apps, pres []string
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".db") {
			continue
		}
		switch {
		case strings.HasPrefix(n, "app-"):
			apps = append(apps, n)
		case strings.HasPrefix(n, "premigrate-"):
			pres = append(pres, n)
		}
	}
	// 文件名含零填充迁移 id + 时间戳，按名倒序≈按新旧倒序，截尾部即删最旧
	pruneTo := func(names []string, keep int) {
		if keep <= 0 {
			return
		}
		sort.Sort(sort.Reverse(sort.StringSlice(names)))
		for i := keep; i < len(names); i++ {
			_ = os.Remove(filepath.Join(s.dir, names[i]))
		}
	}
	pruneTo(apps, s.keep)
	pruneTo(pres, premigrateKeep)
}
