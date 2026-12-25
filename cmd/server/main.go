// Command server 启动 scanfix 扫描修复协作平台（单二进制：API + 内嵌前端）。
package main

import (
	"context"
	"flag"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	webui "scanfix"
	"scanfix/internal/aggregate"
	"scanfix/internal/api"
	"scanfix/internal/auth"
	"scanfix/internal/backup"
	"scanfix/internal/config"
	"scanfix/internal/db"
	"scanfix/internal/exporttask"
	"scanfix/internal/gitfetch"
	"scanfix/internal/parser"
	"scanfix/internal/precheck"
	"scanfix/internal/prsync"
	"scanfix/internal/store"
	"scanfix/internal/tlscert"
)

func main() {
	cfgPath := flag.String("config", "config.json", "配置文件路径")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		slog.Error("加载配置失败", "err", err.Error(), "path", *cfgPath)
		os.Exit(1)
	}
	setupLogger(cfg)

	database, err := db.Open(cfg.Server.DBPath, cfg.Server.BackupDir)
	if err != nil {
		slog.Error("打开数据库失败", "err", err.Error())
		os.Exit(1)
	}
	defer database.Close()

	// 附件存储目录：<db 目录>/uploads（与库同盘同备份策略）
	store.UploadDir = filepath.Join(filepath.Dir(cfg.Server.DBPath), "uploads")

	st := store.New(database)
	st.SetAuditArchive(cfg.Server.AuditArchiveDir, cfg.Server.AuditHotDays, cfg.AuditAutoEnabled())
	if n, err := st.ResetStalePrechecks(context.Background()); err != nil {
		slog.Error("重置卡死预审失败", "err", err.Error())
	} else if n > 0 {
		slog.Info("已重置卡死的预审组", "count", n)
	}
	// 同步中状态同样卡死（进程重启后 sync_status='syncing' 的批次永远等不到收尾），一并重置。
	if n, err := st.ResetStaleSyncing(context.Background()); err != nil {
		slog.Error("重置卡死同步批次失败", "err", err.Error())
	} else if n > 0 {
		slog.Info("已重置卡死的同步批次", "count", n)
	}
	// 账号种子（权限 G1 §4）：仅当 DB users 表为空时，config.json users 迁为 DB 行
	// （明文密码当场 bcrypt 哈希，org=ours，must_change_pw=0——现有密码不变、不强制改密）。
	// DB 有用户后 config users 段不再生效（应从 config 删除该段）。
	if n, err := st.CountUsers(context.Background()); err != nil {
		slog.Error("查询账号数失败", "err", err.Error())
		os.Exit(1)
	} else if n == 0 {
		for _, cu := range cfg.Users {
			hash, err := store.HashPassword(cu.Password)
			if err != nil {
				slog.Error("账号种子哈希失败", "err", err.Error())
				os.Exit(1)
			}
			if _, err := st.CreateUser(context.Background(), store.DBUser{
				Username: cu.Username, PasswordHash: hash, Org: "ours", Role: cu.Role,
			}, "seed"); err != nil {
				slog.Error("账号种子落库失败", "username", cu.Username, "err", err.Error())
				os.Exit(1)
			}
		}
		if len(cfg.Users) > 0 {
			slog.Info("已从 config 种子账号到 DB", "count", len(cfg.Users))
		}
	}
	// 空库守卫：DB 与 config 都没有账号将无人能登录
	if n, err := st.CountUsers(context.Background()); err != nil || n == 0 {
		slog.Error("无任何可用账号（DB users 为空且 config.users 为空）", "err", err)
		os.Exit(1)
	}
	am := auth.NewManager(cfg, st)
	bk := backup.New(database, cfg.Server.BackupDir, cfg.Server.BackupKeep, cfg.BackupInterval())
	bk.SetArchiveSourceDir(cfg.Server.AuditArchiveDir) // 每次定时/手动主库备份时把审计归档库一并快照镜像到 backups/audit-archive/

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bk.Start(ctx)
	st.StartAuditArchiver(ctx)      // 后台按月归档超期审计到独立归档库文件（数据留存不丢失），主库只留热窗口

	// 同步器：定时拉私仓 mirror、识别修复 commit；产物解析走 parser.ParseBatch。
	gm := gitfetch.NewManager(cfg.Git.ReposDir, cfg.Git.Username, cfg.Git.Token, cfg.Git.BlobFilter)
	sy := gitfetch.NewSyncer(st, gm,
		time.Duration(cfg.Sync.IntervalMinutes)*time.Minute, time.Duration(cfg.Sync.RoundTimeoutMinutes)*time.Minute, cfg.Sync.Concurrency,
		cfg.Sync.ExcludePrefixes, cfg.Sync.ExcludeAuthors, cfg.Sync.CommitAuthorWhitelist, cfg.SyncAllBranches(), cfg.SyncCommitScan())
	sy.ParseBatch = func(ctx context.Context, m *gitfetch.Mirror, b store.ScanBatch) error {
		return parser.ParseBatch(ctx, st, gm, m, b)
	}
	sy.SetDailyTime(cfg.Sync.DailyTime)
	// 修复组聚合（设计 8.1）：新 commit 增量归组，参数可配。
	agg := aggregate.New(st, aggregate.Params{
		WindowHours:      cfg.Aggregate.WindowHours,
		JaccardThreshold: cfg.Aggregate.JaccardThreshold,
		TitleRatio:       cfg.Aggregate.TitleRatio,
	})
	// AI 预审（设计 8.2）：新建组 → opencode 异步 job（全局串行 + 同库 debounce 合并）。
	pc := precheck.New(st, gm, cfg.Git.Token, cfg.ResolvedBackends(), cfg.ResolvedStrategy(), cfg.OpenCodeTimeout(),
		cfg.OpenCode.MaxEntries, cfg.OpenCode.DiffKB,
		time.Duration(cfg.OpenCode.DebounceMinutes)*time.Minute)
	sy.AggregateCommit = func(ctx context.Context, lib store.Library, b store.ScanBatch, in store.FixCommitInput) (bool, error) {
		gid, created, newGroup, err := agg.AssignOrCreate(ctx, lib.ID, b.ID, in)
		if err == nil && created && newGroup {
			pc.Enqueue(lib, b.ID, gid)
		}
		return created, err
	}
	// 同步钩子装配：自动发现（sync.auto_discover）挂 DiscoverBatches——存量库同步更新 mirror 后执行，
	// 再由同步器对新增批次库当轮补同步；PR 自动拉取与 AI 并组挂 AfterSync 最后执行。
	// 注：Discover 内部已统一打「自动发现完成」日志，这里不再重复打；失败统一由 RunOnce 记一条错误。
	if cfg.Sync.AutoDiscover {
		sy.DiscoverBatches = func(ctx context.Context) ([]string, error) {
			res, err := gitfetch.Discover(ctx, st, gm, cfg.Git.Token, cfg.Sync.DiscoverOrg, cfg.Sync.DiscoverExclude)
			return res.BatchLibIDs, err
		}
	}
	var afterSync []func(context.Context)
	if cfg.Sync.PRAutoPull {
		afterSync = append(afterSync, func(ctx context.Context) {
			added, updated, skipped, newGroups, err := prsync.SyncAll(ctx, st, cfg.Git.Token, cfg.Sync.PRAuthorWhitelist, cfg.Sync.PRSinceDays, cfg.SyncPRGrouping())
			if err != nil {
				// 不 return：限流提前终止前已建组的事件仍要入预审队列，否则新组永远卡「未预审」（2026-10-26 再审发现）
				slog.Error("PR 自动拉取失败", "err", err.Error())
			}
			if added+updated+skipped > 0 {
				slog.Info("PR 自动拉取完成", "added", added, "updated", updated, "skipped", skipped)
			}
			// PR 驱动新建的组触发 AI 预审（spec M2：同库 debounce 合并）
			for _, ev := range newGroups {
				pc.Enqueue(ev.Lib, "", ev.GroupID)
			}
			// AI 同修复并组：脚本弱相似召回候选对，pi 判定 same_fix 后自动并组（2026-10-17 拍板）。
			// 独立 goroutine + context.Background() 预算（不挤占同步 30min ctx）；
			// 与手动端点共用 mergeMu 互斥，撞锁（手动任务进行中）静默跳过本轮。
			if cfg.SyncPRGrouping() {
				if !pc.TryAIMergeGroups("ai", func(n int, err error) {
					if err != nil {
						slog.Error("AI 并组失败", "err", err.Error())
					} else if n > 0 {
						slog.Info("AI 并组完成", "merged", n)
					}
				}) {
					slog.Info("AI 并组已有任务进行中，跳过本轮")
				}
			}
		})
	}
	if len(afterSync) > 0 {
		sy.AfterSync = func(ctx context.Context) {
			for _, h := range afterSync {
				h(ctx)
			}
		}
	}
	// PR 独立定时拉取（sync.pr_pull_times；与全量同步解耦）
	startPRPullScheduler(ctx, st, cfg.Git.Token, cfg.Sync.PRAuthorWhitelist, cfg.Sync.PRSinceDays, cfg.SyncPRGrouping(), pc, cfg.Sync.PRPullTimes)
	sy.Start(ctx)

	webRoot, err := fs.Sub(webui.Files, "web")
	if err != nil {
		slog.Error("内嵌前端失败", "err", err.Error())
		os.Exit(1)
	}
	srv := api.NewServer(st, am, bk, sy, agg, pc, webRoot, webui.OpenAPISpec)
	exporter := exporttask.New(st, cfg.Server.DBPath)
	exporter.XLSXBuilder = srv.BuildImageXLSX
	srv.SetExportWorker(exporter)
	exporter.Start(ctx)
	// 超时基线（服务对公网开放）：ReadHeader/Read/Idle 防慢速攻击与连接占用；
	// 不设 WriteTimeout——导出大报表/长响应不被掐断。
	httpSrv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// HTTPS：无域名 IP 直连场景，证书不存在则按本机 IP + 配置 IP 自动签发自签名证书。
	if cfg.Server.TLSEnabled {
		gen, hosts, err := tlscert.EnsureSelfSigned(cfg.Server.TLSCert, cfg.Server.TLSKey, cfg.Server.TLSHosts)
		if err != nil {
			slog.Error("准备 TLS 证书失败", "err", err.Error())
			os.Exit(1)
		}
		if gen {
			slog.Info("已自动生成自签名证书", "cert", cfg.Server.TLSCert, "key", cfg.Server.TLSKey, "san", hosts)
		}
	}

	slog.Info("scanfix 启动",
		"addr", cfg.Server.Addr,
		"tls", cfg.Server.TLSEnabled,
		"db", cfg.Server.DBPath,
		"users", len(cfg.Users),
		"tokens", len(cfg.Tokens),
		"backup_interval", cfg.Server.BackupInterval,
		"backup_keep", cfg.Server.BackupKeep,
		"session_ttl", cfg.Server.SessionTTL,
		"log_level", cfg.SlogLevel().String(),
	)

	// 可选：另起一个 HTTP 端口，把所有请求 308 跳转到 HTTPS（仅 TLS 开启时生效）。
	var redirectSrv *http.Server
	if cfg.Server.TLSEnabled && cfg.Server.HTTPRedirect != "" {
		redirectSrv = &http.Server{Addr: cfg.Server.HTTPRedirect, Handler: httpsRedirect(cfg.Server.Addr)}
		go func() {
			if err := redirectSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("HTTP 跳转服务异常", "err", err.Error())
			}
		}()
	}

	go func() {
		var err error
		if cfg.Server.TLSEnabled {
			err = httpSrv.ListenAndServeTLS(cfg.Server.TLSCert, cfg.Server.TLSKey)
		} else {
			err = httpSrv.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			slog.Error("HTTP 服务异常", "err", err.Error())
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("收到退出信号，正在优雅关闭")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if redirectSrv != nil {
		_ = redirectSrv.Shutdown(shutdownCtx)
	}
	_ = httpSrv.Shutdown(shutdownCtx)
	slog.Info("已关闭")
}

// httpsRedirect 把进来的 HTTP 请求 308 跳到同主机的 HTTPS。
// tlsAddr 形如 ":8443"，用于在目标 URL 上补端口（443 则省略）。
func httpsRedirect(tlsAddr string) http.Handler {
	_, port, _ := net.SplitHostPort(tlsAddr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h // 去掉来访的 HTTP 端口，换成 HTTPS 端口
		}
		target := "https://" + host
		if port != "" && port != "443" {
			target += ":" + port
		}
		target += r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
}

func setupLogger(cfg *config.Config) {
	opts := &slog.HandlerOptions{Level: cfg.SlogLevel()}
	var h slog.Handler
	if cfg.Server.LogFormat == "json" {
		h = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	slog.SetDefault(slog.New(h))
}
