// Package api 提供 HTTP 路由、中间件、认证接口与静态资源服务。
package api

import (
	"context"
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
	"scanfix/internal/exporttask"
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
	exporter    *exporttask.Worker
	webFS       fs.FS
	openapiSpec []byte

	cacheMu            sync.Mutex
	responseCache      map[string]responseCacheEntry
	responseInflight   map[string]*responseCacheCall
	responseCacheEpoch uint64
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
	mux.HandleFunc("POST /api/auth/change-password", s.auth(s.changePassword, false))
	// 账号自助申请（免登录，IP 限流）
	mux.HandleFunc("POST /api/auth/apply", s.applyAccount)
	mux.HandleFunc("GET /api/auth/apply/status", s.applyStatus)

	// 账号体系（权限 G1）：admin 全量账号/供应商/我方申请审批
	mux.HandleFunc("GET /api/admin/users", s.adminOrViewer(s.adminListUsers)) // viewer 只读（拍板：不改数据即可看）
	mux.HandleFunc("POST /api/admin/users", s.auth(s.adminCreateUser, true))
	mux.HandleFunc("PUT /api/admin/users/{id}", s.auth(s.adminUpdateUser, true))
	mux.HandleFunc("GET /api/admin/vendors", s.adminOrViewer(s.adminListVendors)) // viewer 只读
	mux.HandleFunc("POST /api/admin/vendors", s.auth(s.adminCreateVendor, true))
	mux.HandleFunc("PUT /api/admin/vendors/{id}", s.auth(s.adminUpdateVendor, true))
	mux.HandleFunc("DELETE /api/admin/vendors/{id}", s.auth(s.adminDeleteVendor, true))
	mux.HandleFunc("GET /api/admin/account-requests", s.adminOrViewer(s.adminListRequests)) // viewer 只读
	mux.HandleFunc("POST /api/admin/account-requests/{id}/approve", s.auth(s.adminApproveRequest, true))
	mux.HandleFunc("POST /api/admin/account-requests/{id}/reject", s.auth(s.adminRejectRequest, true))
	// 供应商管理员：本方 dev/test 账号 + 本方申请审批（handler 内校验 vendor_admin）
	mux.HandleFunc("GET /api/vendor/users", s.auth(s.vendorListUsers, false))
	mux.HandleFunc("POST /api/vendor/users", s.auth(s.vendorCreateUser, false))
	mux.HandleFunc("PUT /api/vendor/users/{id}", s.auth(s.vendorUpdateUser, false))
	mux.HandleFunc("GET /api/vendor/account-requests", s.auth(s.vendorListRequests, false))
	mux.HandleFunc("POST /api/vendor/account-requests/{id}/approve", s.auth(s.vendorApproveRequest, false))
	mux.HandleFunc("POST /api/vendor/account-requests/{id}/reject", s.auth(s.vendorRejectRequest, false))

	// 库
	mux.HandleFunc("GET /api/libraries", s.auth(s.listLibraries, false))
	mux.HandleFunc("POST /api/libraries", s.auth(s.createLibrary, true))
	mux.HandleFunc("POST /api/libraries/sync", s.auth(s.syncLibraries, true))          // 多选库批量同步（admin，任务内逐库串行）
	mux.HandleFunc("POST /api/libraries/assign-owners", s.auth(s.assignOwners, false)) // G3 降权：handler 内 admin 全库 / vendor_admin 本方
	mux.HandleFunc("PUT /api/libraries/assign-vendor", s.auth(s.assignVendor, true))   // G2 批量分配/收回/改派
	mux.HandleFunc("GET /api/vendors", s.auth(s.listVendorsPublic, false))             // 供应商下拉（登录即可）
	mux.HandleFunc("GET /api/libraries/{id}", s.auth(s.scopeRead(skLibrary, s.getLibrary), false))
	mux.HandleFunc("PUT /api/libraries/{id}", s.auth(s.updateLibrary, true))
	mux.HandleFunc("DELETE /api/libraries/{id}", s.auth(s.deleteLibrary, true))
	mux.HandleFunc("GET /api/libraries/{id}/batches", s.auth(s.scopeRead(skLibrary, s.listBatches), false))
	mux.HandleFunc("GET /api/batches", s.auth(s.listAllBatches, false))

	// 扫描批次
	mux.HandleFunc("POST /api/libraries/{id}/batches", s.auth(s.createBatch, true))
	mux.HandleFunc("POST /api/libraries/{id}/sync", s.auth(s.syncLibrary, true)) // 单库同步（admin，异步）
	mux.HandleFunc("GET /api/batches/{id}", s.auth(s.scopeRead(skBatch, s.getBatch), false))
	mux.HandleFunc("PUT /api/batches/{id}", s.auth(s.updateBatch, true))
	mux.HandleFunc("DELETE /api/batches/{id}", s.auth(s.deleteBatch, true))

	// 白盒问题（终版单一口径：仅开发单侧确认，dev_verdict；测试列只存历史数据）
	mux.HandleFunc("GET /api/batches/{id}/findings", s.auth(s.scopeRead(skBatch, s.listFindings), false))
	mux.HandleFunc("GET /api/findings", s.auth(s.listAllFindings, false))
	mux.HandleFunc("PUT /api/findings/{id}/dev-confirm", s.auth(s.devConfirm, false))
	mux.HandleFunc("GET /api/issues/{id}", s.auth(s.scopeRead(skFinding, s.getIssue), false))

	// 用例三表（demo/blackbox/graybox）
	mux.HandleFunc("GET /api/batches/{id}/cases", s.auth(s.scopeRead(skBatch, s.listCases), false))
	mux.HandleFunc("GET /api/batches/{id}/review-ledger", s.auth(s.scopeRead(skBatch, s.listReviewLedger), false))
	mux.HandleFunc("GET /api/batches/{id}/reports", s.auth(s.scopeRead(skBatch, s.listReports), false))
	mux.HandleFunc("GET /api/batches/{id}/reports/{kind}", s.auth(s.scopeRead(skBatch, s.getReport), false))
	mux.HandleFunc("GET /api/cases/{type}/{id}", s.auth(s.scopeRead(skCase, s.getCase), false))
	mux.HandleFunc("PUT /api/cases/{type}/{id}/dev-confirm", s.auth(s.caseConfirm("dev"), false))
	mux.HandleFunc("PUT /api/cases/{type}/{id}/test-confirm", s.auth(s.caseConfirm("test"), false))
	mux.HandleFunc("POST /api/cases/{type}/{id}/to-issue", s.auth(s.caseToIssue, false))
	mux.HandleFunc("DELETE /api/cases/{type}/{id}/links/{findingId}", s.auth(s.unlinkCaseIssue, false))
	mux.HandleFunc("DELETE /api/findings/{id}", s.auth(s.deleteFinding, false))

	// 修复组
	mux.HandleFunc("GET /api/fix-groups", s.auth(s.listFixGroups, false))
	mux.HandleFunc("GET /api/fix-groups/{id}", s.auth(s.scopeRead(skGroup, s.getFixGroup), false))
	mux.HandleFunc("PUT /api/fix-groups/{id}", s.auth(s.confirmFixGroup, false))
	mux.HandleFunc("PUT /api/fix-groups/{id}/commits", s.auth(s.moveCommit, false))
	mux.HandleFunc("DELETE /api/fix-groups/{id}", s.auth(s.deleteFixGroup, false))
	mux.HandleFunc("PUT /api/fix-commits/{id}/links", s.auth(s.setCommitLinks, false))
	mux.HandleFunc("POST /api/fix-groups/{id}/links", s.auth(s.addGroupLink, false))
	mux.HandleFunc("DELETE /api/fix-groups/{id}/links", s.auth(s.removeGroupLink, false))
	mux.HandleFunc("POST /api/fix-groups/{id}/precheck", s.auth(s.retryPrecheck, false))
	mux.HandleFunc("GET /api/fix-groups/{id}/pr-commits", s.auth(s.scopeRead(skGroup, s.groupPRCommits), false)) // 归属校验先于缓存
	mux.HandleFunc("GET /api/libraries/{id}/link-candidates", s.auth(s.scopeRead(skLibrary, s.linkCandidates), false))

	// 验证测试集
	mux.HandleFunc("GET /api/batches/{id}/test-suites", s.auth(s.scopeRead(skBatch, s.listTestSuites), false))
	mux.HandleFunc("PUT /api/test-suite-cases/{id}/verify", s.auth(s.verifySuiteCase, false))
	mux.HandleFunc("PUT /api/test-suite-cases/{id}/dev-verify", s.auth(s.devVerifySuiteCase, false))
	mux.HandleFunc("GET /api/test-suites/template", s.auth(s.suiteTemplate, false))
	mux.HandleFunc("GET /api/test-suites/counts", s.auth(s.suiteCounts, false))

	// 原库 PR
	mux.HandleFunc("GET /api/upstream-prs", s.auth(s.listPRs, false))
	mux.HandleFunc("POST /api/upstream-prs", s.auth(s.createPR, false))
	mux.HandleFunc("PUT /api/upstream-prs/{id}", s.auth(s.updatePR, false))
	mux.HandleFunc("DELETE /api/upstream-prs/{id}", s.auth(s.deletePR, false))

	// 项目验收（admin/我方 test 编辑；全员可读，vendor 阵营经 LibScope 仅本方库）
	mux.HandleFunc("GET /api/acceptance", s.auth(s.listAcceptance, false))
	mux.HandleFunc("GET /api/acceptance/export", s.auth(s.exportAcceptance, false))
	mux.HandleFunc("POST /api/acceptance/assign", s.auth(s.assignAcceptance, false))
	mux.HandleFunc("POST /api/libraries/{id}/acceptance/issues", s.auth(s.createAcceptanceIssue, false))
	mux.HandleFunc("PUT /api/libraries/{id}/acceptance", s.auth(s.setAcceptance, false))
	mux.HandleFunc("GET /api/acceptance/issues/{id}", s.auth(s.getAcceptanceIssueDetail, false))
	mux.HandleFunc("PUT /api/acceptance/issues/{id}", s.auth(s.updateAcceptanceIssue, false))
	mux.HandleFunc("DELETE /api/acceptance/issues/{id}", s.auth(s.deleteAcceptanceIssue, false))
	mux.HandleFunc("GET /api/acceptance/issues/{id}/feedback", s.auth(s.listAcceptanceIssueFeedback, false))
	mux.HandleFunc("GET /api/libraries/{id}/feedback", s.auth(s.listLibraryFeedback, false))
	mux.HandleFunc("POST /api/libraries/{id}/feedback", s.auth(s.createFeedback, false))
	mux.HandleFunc("GET /api/feedback/{id}", s.auth(s.getFeedbackThread, false))
	mux.HandleFunc("POST /api/feedback/{id}/replies", s.auth(s.replyFeedback, false))
	mux.HandleFunc("POST /api/feedback/{id}/review", s.auth(s.reviewFeedback, false))

	// 统计
	mux.HandleFunc("GET /api/stats", s.auth(s.stats, false))
	mux.HandleFunc("GET /api/todos/count", s.auth(s.todosCount, false))
	mux.HandleFunc("GET /api/todos", s.auth(s.todosList, false))
	mux.HandleFunc("GET /api/todos/summary", s.auth(s.todosSummary, false))
	mux.HandleFunc("POST /api/admin/todos/run", s.auth(s.todosRun, true))
	mux.HandleFunc("GET /api/stats/funnel", s.auth(s.statsFunnel, false))
	mux.HandleFunc("GET /api/stats/members", s.auth(s.statsMembers, false))
	mux.HandleFunc("GET /api/libraries/{id}/progress", s.auth(s.scopeRead(skLibrary, s.libraryProgress), false))
	mux.HandleFunc("GET /api/libraries-progress", s.auth(s.allLibraryProgress, false))
	mux.HandleFunc("GET /api/meta/filters", s.auth(s.metaFilters, false))
	mux.HandleFunc("GET /api/meta/problem-types", s.auth(s.getProblemTypes, false))
	mux.HandleFunc("POST /api/meta/problem-types", s.auth(s.postProblemType, false))
	mux.HandleFunc("PUT /api/admin/problem-types", s.auth(s.putProblemTypes, true))

	// Excel 导出（二期；登录即可下载）
	mux.HandleFunc("GET /api/export/whitebox.xlsx", s.auth(s.exportWhitebox, false))
	mux.HandleFunc("GET /api/export/blackbox.xlsx", s.auth(s.exportBlackbox, false))
	mux.HandleFunc("GET /api/export/demo.xlsx", s.auth(s.exportDemo, false))
	mux.HandleFunc("GET /api/export/graybox.xlsx", s.auth(s.exportGraybox, false))
	mux.HandleFunc("GET /api/export/batch.xlsx", s.auth(s.exportBatch, false))
	mux.HandleFunc("GET /api/export/libraries.xlsx", s.auth(s.exportLibraries, false))
	// 图片附件异步导出（表格不再嵌图；全员本人任务，admin 可管理全部）
	mux.HandleFunc("GET /api/export/preflight", s.auth(s.exportPreflight, false))
	mux.HandleFunc("POST /api/export-tasks", s.auth(s.createExportTask, false))
	mux.HandleFunc("GET /api/export-tasks", s.auth(s.listExportTasks, false))
	mux.HandleFunc("GET /api/export-tasks/{id}", s.auth(s.getExportTask, false))
	mux.HandleFunc("GET /api/export-tasks/{id}/file", s.auth(s.downloadExportTask, false))
	mux.HandleFunc("POST /api/export-tasks/{id}/cancel", s.auth(s.cancelExportTask, false))
	mux.HandleFunc("POST /api/export-tasks/{id}/retry", s.auth(s.retryExportTask, false))
	mux.HandleFunc("DELETE /api/export-tasks/{id}", s.auth(s.deleteExportTask, false))
	mux.HandleFunc("GET /api/rounds", s.auth(s.listRounds, false))
	mux.HandleFunc("POST /api/rounds", s.auth(s.createRound, false))
	mux.HandleFunc("PUT /api/rounds/{id}", s.auth(s.updateRound, false))
	mux.HandleFunc("DELETE /api/rounds/{id}", s.auth(s.deleteRound, false))
	mux.HandleFunc("POST /api/rounds/{id}/review", s.auth(s.reviewRound, false))
	mux.HandleFunc("GET /api/attachments", s.auth(s.listAttachments, false))
	mux.HandleFunc("POST /api/attachments", s.auth(s.uploadAttachment, false))
	mux.HandleFunc("GET /api/attachments/{id}/file", s.auth(s.serveAttachment, false))
	mux.HandleFunc("DELETE /api/attachments/{id}", s.auth(s.deleteAttachment, false))

	// 同步
	mux.HandleFunc("POST /api/sync/run", s.auth(s.syncRun, true))
	mux.HandleFunc("POST /api/batches/{id}/reset-baseline", s.auth(s.resetBaseline, true))
	mux.HandleFunc("POST /api/admin/reaggregate", s.auth(s.reaggregate, true))
	mux.HandleFunc("POST /api/admin/regroup-prs", s.auth(s.regroupPRs, true))
	mux.HandleFunc("POST /api/admin/precheck-retry-failed", s.auth(s.precheckRetryFailed, true))
	mux.HandleFunc("POST /api/admin/ai-merge-groups", s.auth(s.aiMergeGroups, true)) // AI 同修复并组（手动触发）
	mux.HandleFunc("GET /api/sync/status", s.auth(s.syncStatus, false))

	// 人员别名映射（G4 归属口径：admin 全表写；vendor_admin 本方人员 CRUD；登录可读按归属过滤）
	mux.HandleFunc("GET /api/user-aliases", s.auth(s.listUserAliases, false))
	mux.HandleFunc("POST /api/user-aliases", s.auth(s.createUserAlias, false))
	mux.HandleFunc("PUT /api/user-aliases/{id}", s.auth(s.updateUserAlias, false))
	mux.HandleFunc("DELETE /api/user-aliases/{id}", s.auth(s.deleteUserAlias, false))

	// 管理(admin；G4：审计/备份的读端点对 viewer 放开只读)
	mux.HandleFunc("GET /api/admin/backups", s.adminOrViewer(s.listBackups))
	mux.HandleFunc("POST /api/admin/backups", s.auth(s.runBackup, true))
	// 备份文件含全量数据（含密码哈希），下载仅限 admin；viewer 只看列表
	mux.HandleFunc("GET /api/admin/backups/{name}", s.auth(s.downloadBackup, true))
	mux.HandleFunc("GET /api/admin/audit-log", s.adminOrViewer(s.auditLog))
	mux.HandleFunc("GET /api/admin/audit-archives", s.adminOrViewer(s.auditArchives))
	mux.HandleFunc("POST /api/admin/audit-archives/run", s.auth(s.runAuditArchive, true))
	mux.HandleFunc("DELETE /api/admin/audit-log", s.auth(s.purgeAuditLog, true))

	// 静态前端（SPA 回退到 index.html）
	mux.Handle("/", s.spa())

	return s.chain(mux)
}

// auth 包装：要求登录；adminOnly 时要求 admin。
// 首登强制改密（权限 G1 §5）：must_change_pw 账号只放行 me/logout/change-password，其余 403。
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
		if id.MustChangePw {
			switch r.URL.Path {
			case "/api/auth/me", "/api/auth/logout", "/api/auth/change-password":
				// 放行
			default:
				writeJSON(w, 403, map[string]string{"error": "首次登录需先修改密码", "code": "must_change_pw"})
				return
			}
		}
		if ri := reqInfoFrom(r.Context()); ri != nil {
			ri.user, ri.role = id.Username, id.Role
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), id)))
	}
}

// adminOrViewer 平台级读端点（权限 G4：审计/备份列表对我方 viewer 放开只读；写端点维持 adminOnly）。
func (s *Server) adminOrViewer(next http.HandlerFunc) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request) {
		id := auth.FromContext(r.Context())
		if !id.IsAdmin() && !id.IsViewer() {
			writeErr(w, 403, "需要管理员权限")
			return
		}
		next(w, r)
	}, false)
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
	tok, u, ok := s.am.Login(r.Context(), in.Username, in.Password)
	if !ok {
		writeErr(w, 401, "用户名或密码错误")
		return
	}
	if ri := reqInfoFrom(r.Context()); ri != nil {
		ri.user, ri.role = in.Username, u.Role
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
	out, err := s.identityResponse(r.Context(), u.Username, u.Role, u.Org, u.VendorID, u.MustChangePw, false, s.st.UserDisplayName(r.Context(), u.Username), u.SuggestChangePw)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// identityResponse 组装 login/me 统一身份响应：identityJSON + dual_libs 库级双责任人豁免集
// （login 与 me 走同一组装，避免新登录会话缺 dual_libs 导致行级双列放开不生效）。
func (s *Server) identityResponse(ctx context.Context, username, role, org, vendorID string, mustChangePw, isToken bool, name string, suggestChangePw bool) (map[string]any, error) {
	out := identityJSON(username, role, org, vendorID, mustChangePw, isToken, name, suggestChangePw)
	// 库级双责任人豁免：该用户命中豁免的库 id 集（前端行级双列放开用；must_change_pw 会话同样可查，无额外前置）
	dualLibs, err := s.st.DualOwnerLibraryIDs(ctx, username, name)
	if err != nil {
		return nil, err
	}
	out["dual_libs"] = dualLibs
	return out, nil
}

// identityJSON 登录/me 统一响应体（权限 G1 §5：带 org/vendor_id/must_change_pw；name=申请时登记的姓名，与用户名不同才非空）。
func identityJSON(username, role, org, vendorID string, mustChangePw, isToken bool, name string, suggestChangePw bool) map[string]any {
	return map[string]any{
		"username":          username,
		"name":              name,
		"role":              role,
		"org":               org,
		"vendor_id":         vendorID,
		"must_change_pw":    mustChangePw,
		"suggest_change_pw": suggestChangePw,
		"is_token":          isToken,
	}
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
	name := s.st.UserDisplayName(r.Context(), id.Username)
	out, err := s.identityResponse(r.Context(), id.Username, id.Role, id.Org, id.VendorID, id.MustChangePw, id.IsToken, name, id.SuggestChangePw)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// ---------- 公共 helper ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	// SQLite 写锁超时（SQLITE_BUSY / database is locked）统一映射 503 与可读提示：
	// 避免部分接口以 400 直接外抛原始锁错误，引导用户稍后重试而不是误以为参数错误。
	if strings.Contains(msg, "database is locked (") || strings.Contains(msg, "(SQLITE_BUSY)") || strings.Contains(msg, "database table is locked") {
		slog.Error("写锁超时返回 503", "orig_status", status, "err", msg)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "数据库正忙，请稍后重试"})
		return
	}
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
