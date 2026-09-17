// Package api 提供 HTTP 路由、中间件、认证接口与静态资源服务。
package api

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"scanfix/internal/aggregate"
	"scanfix/internal/auth"
	"scanfix/internal/backup"
	"scanfix/internal/gitfetch"
	"scanfix/internal/precheck"
	"scanfix/internal/store"
)

// Server 持有依赖并构建路由。
type Server struct {
	st          *store.Store
	am          *auth.Manager
	bk          *backup.Service
	sync        *gitfetch.Syncer
	agg         *aggregate.Aggregator
	pc          *precheck.Prechecker
	webFS       fs.FS
	openapiSpec []byte
}

// NewServer 创建 API server。webRoot 是内嵌前端的子文件系统(根为 web/)；
// openapiSpec 是内嵌的 OpenAPI 规范字节，供在线文档使用。sync 可为 nil（未启用同步）。
func NewServer(st *store.Store, am *auth.Manager, bk *backup.Service, sync *gitfetch.Syncer, agg *aggregate.Aggregator, pc *precheck.Prechecker, webRoot fs.FS, openapiSpec []byte) *Server {
	return &Server{st: st, am: am, bk: bk, sync: sync, agg: agg, pc: pc, webFS: webRoot, openapiSpec: openapiSpec}
}

// Handler 返回完整的 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})

	// 在线 API 文档（免认证）
	mux.HandleFunc("GET /api/docs", s.serveDocs)
	mux.HandleFunc("GET /api/openapi.yaml", s.serveOpenAPISpec)

	// 认证
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.auth(s.logout, false))
	mux.HandleFunc("GET /api/auth/me", s.auth(s.me, false))

	// 库
	mux.HandleFunc("GET /api/libraries", s.auth(s.listLibraries, false))
	mux.HandleFunc("POST /api/libraries", s.auth(s.createLibrary, true))
	mux.HandleFunc("POST /api/libraries/assign-owners", s.auth(s.assignOwners, true))
	mux.HandleFunc("GET /api/libraries/{id}", s.auth(s.getLibrary, false))
	mux.HandleFunc("PUT /api/libraries/{id}", s.auth(s.updateLibrary, true))
	mux.HandleFunc("DELETE /api/libraries/{id}", s.auth(s.deleteLibrary, true))
	mux.HandleFunc("GET /api/libraries/{id}/batches", s.auth(s.listBatches, false))
	mux.HandleFunc("GET /api/batches", s.auth(s.listAllBatches, false))

	// 扫描批次
	mux.HandleFunc("POST /api/libraries/{id}/batches", s.auth(s.createBatch, true))
	mux.HandleFunc("GET /api/batches/{id}", s.auth(s.getBatch, false))
	mux.HandleFunc("PUT /api/batches/{id}", s.auth(s.updateBatch, true))
	mux.HandleFunc("DELETE /api/batches/{id}", s.auth(s.deleteBatch, true))

	// 白盒问题（骨架：列表 + 双角色确认；黑盒/灰盒/Demo/测试集/修复组接口随迭代追加）
	mux.HandleFunc("GET /api/batches/{id}/findings", s.auth(s.listFindings, false))
	mux.HandleFunc("GET /api/findings", s.auth(s.listAllFindings, false))
	mux.HandleFunc("PUT /api/findings/{id}/dev-confirm", s.auth(s.devConfirm, false))
	mux.HandleFunc("PUT /api/findings/{id}/test-confirm", s.auth(s.testConfirm, false))
	mux.HandleFunc("GET /api/issues/{id}", s.auth(s.getIssue, false))

	// 用例三表（demo/blackbox/graybox）
	mux.HandleFunc("GET /api/batches/{id}/cases", s.auth(s.listCases, false))
	mux.HandleFunc("GET /api/batches/{id}/review-ledger", s.auth(s.listReviewLedger, false))
	mux.HandleFunc("GET /api/batches/{id}/reports", s.auth(s.listReports, false))
	mux.HandleFunc("GET /api/batches/{id}/reports/{kind}", s.auth(s.getReport, false))
	mux.HandleFunc("GET /api/cases/{type}/{id}", s.auth(s.getCase, false))
	mux.HandleFunc("PUT /api/cases/{type}/{id}/dev-confirm", s.auth(s.caseConfirm("dev"), false))
	mux.HandleFunc("PUT /api/cases/{type}/{id}/test-confirm", s.auth(s.caseConfirm("test"), false))
	mux.HandleFunc("POST /api/cases/{type}/{id}/to-issue", s.auth(s.caseToIssue, false))

	// 修复组
	mux.HandleFunc("GET /api/fix-groups", s.auth(s.listFixGroups, false))
	mux.HandleFunc("GET /api/fix-groups/{id}", s.auth(s.getFixGroup, false))
	mux.HandleFunc("PUT /api/fix-groups/{id}", s.auth(s.confirmFixGroup, false))
	mux.HandleFunc("PUT /api/fix-groups/{id}/commits", s.auth(s.moveCommit, false))
	mux.HandleFunc("DELETE /api/fix-groups/{id}", s.auth(s.deleteFixGroup, false))
	mux.HandleFunc("PUT /api/fix-commits/{id}/links", s.auth(s.setCommitLinks, false))
	mux.HandleFunc("POST /api/fix-groups/{id}/links", s.auth(s.addGroupLink, false))
	mux.HandleFunc("DELETE /api/fix-groups/{id}/links", s.auth(s.removeGroupLink, false))
	mux.HandleFunc("POST /api/fix-groups/{id}/precheck", s.auth(s.retryPrecheck, false))
	mux.HandleFunc("GET /api/fix-groups/{id}/pr-commits", s.auth(s.groupPRCommits, false))
	mux.HandleFunc("GET /api/libraries/{id}/link-candidates", s.auth(s.linkCandidates, false))

	// 验证测试集
	mux.HandleFunc("GET /api/batches/{id}/test-suites", s.auth(s.listTestSuites, false))
	mux.HandleFunc("PUT /api/test-suite-cases/{id}/verify", s.auth(s.verifySuiteCase, false))
	mux.HandleFunc("PUT /api/test-suite-cases/{id}/dev-verify", s.auth(s.devVerifySuiteCase, false))
	mux.HandleFunc("GET /api/test-suites/template", s.auth(s.suiteTemplate, false))
	mux.HandleFunc("GET /api/test-suites/counts", s.auth(s.suiteCounts, false))

	// 原库 PR
	mux.HandleFunc("GET /api/upstream-prs", s.auth(s.listPRs, false))
	mux.HandleFunc("POST /api/upstream-prs", s.auth(s.createPR, false))
	mux.HandleFunc("PUT /api/upstream-prs/{id}", s.auth(s.updatePR, false))
	mux.HandleFunc("DELETE /api/upstream-prs/{id}", s.auth(s.deletePR, false))

	// 统计
	mux.HandleFunc("GET /api/stats", s.auth(s.stats, false))
	mux.HandleFunc("GET /api/stats/funnel", s.auth(s.statsFunnel, false))
	mux.HandleFunc("GET /api/stats/members", s.auth(s.statsMembers, false))
	mux.HandleFunc("GET /api/libraries/{id}/progress", s.auth(s.libraryProgress, false))
	mux.HandleFunc("GET /api/libraries-progress", s.auth(s.allLibraryProgress, false))
	mux.HandleFunc("GET /api/meta/filters", s.auth(s.metaFilters, false))
	mux.HandleFunc("GET /api/meta/problem-types", s.auth(s.getProblemTypes, false))
	mux.HandleFunc("PUT /api/admin/problem-types", s.auth(s.putProblemTypes, true))

	// 问题族（人工建族/挂族/摘族，写操作 dev/admin）
	mux.HandleFunc("GET /api/libraries/{id}/families", s.auth(s.listFamilies, false))
	mux.HandleFunc("GET /api/families", s.auth(s.listAllFamilies, false))
	mux.HandleFunc("POST /api/libraries/{id}/families", s.auth(s.createFamily, false))
	mux.HandleFunc("POST /api/libraries/{id}/families/ai-merge", s.auth(s.aiMergeFamilies, false))
	mux.HandleFunc("PUT /api/families/{id}", s.auth(s.updateFamily, false))
	mux.HandleFunc("DELETE /api/families/{id}", s.auth(s.deleteFamily, false))
	mux.HandleFunc("PUT /api/families/{id}/findings", s.auth(s.attachFinding, false))
	mux.HandleFunc("DELETE /api/families/{id}/findings/{findingId}", s.auth(s.detachFinding, false))

	// Excel 导出（二期；登录即可下载）
	mux.HandleFunc("GET /api/export/whitebox.xlsx", s.auth(s.exportWhitebox, false))
	mux.HandleFunc("GET /api/export/blackbox.xlsx", s.auth(s.exportBlackbox, false))

	// 同步
	mux.HandleFunc("POST /api/sync/run", s.auth(s.syncRun, true))
	mux.HandleFunc("POST /api/batches/{id}/reset-baseline", s.auth(s.resetBaseline, true))
	mux.HandleFunc("POST /api/admin/reaggregate", s.auth(s.reaggregate, true))
	mux.HandleFunc("POST /api/admin/regroup-prs", s.auth(s.regroupPRs, true))
	mux.HandleFunc("POST /api/admin/precheck-retry-failed", s.auth(s.precheckRetryFailed, true))
	mux.HandleFunc("GET /api/sync/status", s.auth(s.syncStatus, false))

	// 人员别名映射（admin 写，登录可读）
	mux.HandleFunc("GET /api/user-aliases", s.auth(s.listUserAliases, false))
	mux.HandleFunc("POST /api/user-aliases", s.auth(s.createUserAlias, true))
	mux.HandleFunc("PUT /api/user-aliases/{id}", s.auth(s.updateUserAlias, true))
	mux.HandleFunc("DELETE /api/user-aliases/{id}", s.auth(s.deleteUserAlias, true))

	// 管理(admin)
	mux.HandleFunc("GET /api/admin/backups", s.auth(s.listBackups, true))
	mux.HandleFunc("POST /api/admin/backups", s.auth(s.runBackup, true))
	mux.HandleFunc("GET /api/admin/backups/{name}", s.auth(s.downloadBackup, true))
	mux.HandleFunc("GET /api/admin/audit-log", s.auth(s.auditLog, true))
	mux.HandleFunc("DELETE /api/admin/audit-log", s.auth(s.purgeAuditLog, true))

	// 静态前端（SPA 回退到 index.html）
	mux.Handle("/", s.spa())

	return s.chain(mux)
}

// auth 包装：要求登录；adminOnly 时要求 admin。
func (s *Server) auth(next http.HandlerFunc, adminOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.am.Resolve(r)
		if !ok {
			writeErr(w, 401, "未登录或凭证无效")
			return
		}
		if adminOnly && !id.IsAdmin() {
			writeErr(w, 403, "需要管理员权限")
			return
		}
		if ri := reqInfoFrom(r.Context()); ri != nil {
			ri.user, ri.role = id.Username, id.Role
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), id)))
	}
}

// spa 服务内嵌前端：命中文件则返回，否则回退 index.html。
// embed 文件 ModTime 为零，http.FileServer 发不出 Last-Modified，浏览器每次都全量重传；
// 这里自行读字节（embed 常驻内存，成本低）算内容 ETag，配合 no-cache 让刷新/重开页面走 304。
func (s *Server) spa() http.Handler {
	type cachedFile struct {
		data  []byte
		etag  string
		ctype string
	}
	var mu sync.Mutex
	cache := map[string]*cachedFile{} // 进程内不变（embed），缓存安全
	load := func(name string) *cachedFile {
		mu.Lock()
		defer mu.Unlock()
		if cf, ok := cache[name]; ok {
			return cf
		}
		b, err := fs.ReadFile(s.webFS, name)
		if err != nil {
			return nil
		}
		sum := sha1.Sum(b)
		ctype := mime.TypeByExtension(path.Ext(name))
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		cf := &cachedFile{data: b, etag: `"` + hex.EncodeToString(sum[:8]) + `"`, ctype: ctype}
		cache[name] = cf
		return cf
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		cf := load(p)
		if cf == nil {
			// 未命中静态文件 -> 回退 index.html（前端路由）
			if cf = load("index.html"); cf == nil {
				http.NotFound(w, r)
				return
			}
		}
		h := w.Header()
		h.Set("Content-Type", cf.ctype)
		h.Set("ETag", cf.etag)
		h.Set("Cache-Control", "no-cache") // 每次都来校验，ETag 命中则 304 不传体
		if r.Header.Get("If-None-Match") == cf.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(cf.data)
	})
}

// ---------- 认证接口 ----------

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	tok, role, ok := s.am.Login(in.Username, in.Password)
	if !ok {
		writeErr(w, 401, "用户名或密码错误")
		return
	}
	if ri := reqInfoFrom(r.Context()); ri != nil {
		ri.user, ri.role = in.Username, role
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// TLS 或 nginx 反代终结 TLS（X-Forwarded-Proto=https）时只允许加密通道携带会话
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		MaxAge: int(s.am.SessionTTL().Seconds()),
	})
	writeJSON(w, 200, map[string]any{"username": in.Username, "role": role})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		s.am.Logout(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	writeJSON(w, 200, map[string]any{
		"username": id.Username,
		"role":     id.Role,
		"is_token": id.IsToken,
	})
}

// ---------- 公共 helper ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	if status >= 500 {
		// 500 详情进日志（访问日志只有状态码，排障需要错误原文）
		slog.Error("内部错误", "status", status, "err", msg)
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// pathID 取路径中的 {id}；空则视为非法。
func pathID(r *http.Request) (string, bool) {
	v := r.PathValue("id")
	if v == "" {
		return "", false
	}
	return v, true
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}

func intQuery(r *http.Request, key string, def int) int {
	if v := r.URL.Query().Get(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
