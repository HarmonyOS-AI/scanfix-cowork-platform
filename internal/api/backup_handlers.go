package api

import (
	"log/slog"
	"net/http"
	"path/filepath"
)

// listBackups 列出备份文件。
func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	out, err := s.bk.List()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// runBackup 手动触发一次备份。
func (s *Server) runBackup(w http.ResponseWriter, r *http.Request) {
	name, err := s.bk.RunOnce(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	slog.Info("手动备份完成", "db", name)
	writeJSON(w, 200, map[string]string{"name": name})
}

// downloadBackup 下载备份文件。
func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, err := s.bk.Path(name)
	if err != nil {
		writeErr(w, 404, "备份不存在或文件名非法")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(p)+`"`)
	http.ServeFile(w, r, p)
}
