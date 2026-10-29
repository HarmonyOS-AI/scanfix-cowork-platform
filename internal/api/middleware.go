package api

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// reqInfo 请求级上下文：请求 ID + 解析出的身份（供访问日志/错误日志关联）。
type reqInfo struct {
	id   string
	user string
	role string
}

type reqInfoKey struct{}

func reqInfoFrom(ctx context.Context) *reqInfo {
	ri, _ := ctx.Value(reqInfoKey{}).(*reqInfo)
	return ri
}

func reqID(ctx context.Context) string {
	if ri := reqInfoFrom(ctx); ri != nil {
		return ri.id
	}
	return ""
}

func newReqID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// statusRecorder 捕获响应状态码与字节数，供访问日志使用。
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusRecorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// chain 组合中间件：安全响应头 -> requestID -> 访问日志 -> gzip -> panic 兜底 -> 待办写后失效 -> 业务 handler。
func (s *Server) chain(h http.Handler) http.Handler {
	return securityHeaders(s.withRequestID(s.accessLog(gzipMiddleware(s.recoverPanic(s.invalidateTodosOnWrite(h))))))
}

// invalidateTodosOnWrite 任意业务写请求后清空本 Store 的待办与统计短缓存。
// 不逐项维护失效规则，避免新增操作漏接导致已完成待办/旧统计残留；失败请求也清空，代价仅是下一读重算。
func (s *Server) invalidateTodosOnWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			s.st.InvalidateTodoCache()
			s.invalidateResponseCache()
		}
	})
}

// gzipResponseWriter 惰性切换压缩输出：204/304 等无体响应不带 Content-Encoding。
type gzipResponseWriter struct {
	http.ResponseWriter
	gz *gzip.Writer
	on bool
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if code == http.StatusNoContent || code == http.StatusNotModified {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	w.Header().Del("Content-Length")
	w.on = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) Write(b []byte) (int, error) {
	if !w.on {
		w.WriteHeader(http.StatusOK)
	}
	return w.gz.Write(b)
}

// gzipMiddleware 对声明 Accept-Encoding: gzip 的客户端压缩响应（app.js/API JSON 是体积大头）。
func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gz, err := gzip.NewWriterLevel(w, gzip.DefaultCompression)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		defer gz.Close()
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, gz: gz}, r)
	})
}

// securityHeaders 基础安全响应头（SPA 内联脚本多，严格 CSP 暂不上）。
// X-Frame-Options=SAMEORIGIN：允许同源 iframe（使用说明页内嵌 /api/docs Swagger），仍禁跨站嵌套。
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ri := &reqInfo{id: newReqID()}
		w.Header().Set("X-Request-ID", ri.id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reqInfoKey{}, ri)))
	})
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		ri := reqInfoFrom(r.Context())
		args := []any{
			"req_id", reqID(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"dur_ms", time.Since(start).Milliseconds(),
			"bytes", rec.bytes,
			"ip", clientIP(r),
		}
		if ri != nil && ri.user != "" {
			args = append(args, "user", ri.user)
		}
		switch {
		case rec.status >= 500:
			slog.Error("http", args...)
		case rec.status >= 400:
			slog.Warn("http", args...)
		default:
			slog.Info("http", args...)
		}
	})
}

func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rv := recover(); rv != nil {
				slog.Error("panic",
					"req_id", reqID(r.Context()),
					"method", r.Method, "path", r.URL.Path,
					"recover", rv,
					"stack", string(debug.Stack()))
				writeErr(w, http.StatusInternalServerError, "服务器内部错误")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		if i := strings.IndexByte(f, ','); i >= 0 {
			return strings.TrimSpace(f[:i])
		}
		return strings.TrimSpace(f)
	}
	if f := r.Header.Get("X-Real-IP"); f != "" {
		return f
	}
	return r.RemoteAddr
}
