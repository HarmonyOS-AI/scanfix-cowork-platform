// 验证测试集 API：列表、逐条验证（测试列/开发自验列）、空模板下载。
package api

import (
	"net/http"

	"scanfix/internal/auth"
)

// listTestSuites GET /api/batches/{id}/test-suites
func (s *Server) listTestSuites(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	out, err := s.st.ListTestSuites(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 同批次同库：解析一次归属算 writable（G4 行级下发）；library_id 随行下发（双责任人豁免行级判断用）
	if libID, err := s.st.BatchLibraryID(r.Context(), r.PathValue("id")); err == nil && libID != "" {
		if vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID); err == nil {
			wr := markWritable(id, vendorID)
			for si := range out {
				for ci := range out[si].Cases {
					out[si].Cases[ci].Writable = wr
					out[si].Cases[ci].LibraryID = libID
				}
			}
		}
	}
	writeJSON(w, 200, out)
}

// verifySuiteCase 测试列：PUT /api/test-suite-cases/{id}/verify（test/admin）。
func (s *Server) verifySuiteCase(w http.ResponseWriter, r *http.Request) {
	s.suiteCaseVerify(w, r, "test")
}

// devVerifySuiteCase 开发自验列：PUT /api/test-suite-cases/{id}/dev-verify（dev/admin）。
func (s *Server) devVerifySuiteCase(w http.ResponseWriter, r *http.Request) {
	s.suiteCaseVerify(w, r, "dev")
}

func (s *Server) suiteCaseVerify(w http.ResponseWriter, r *http.Request, role string) {
	id := auth.FromContext(r.Context())
	ok, err := s.roleGate(r.Context(), r, id, skSuiteCase, role)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		if role == "test" {
			writeErr(w, 403, "需要测试角色")
		} else {
			writeErr(w, 403, "需要开发角色")
		}
		return
	}
	if !s.libWriteGate(w, r, skSuiteCase) {
		return
	}
	var in struct {
		Result string `json:"result"`
		Note   string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	ok, err = s.st.VerifySuiteCase(r.Context(), r.PathValue("id"), role, in.Result, in.Note, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "用例不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, role+"_verify", "test_suite_case", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// suiteTemplate GET /api/test-suites/template — 下载 fix_verify/test-cases.json 空模板。
func (s *Server) suiteTemplate(w http.ResponseWriter, r *http.Request) {
	tpl := `{
  "suite": {"id": "fix-verify-<批次>", "name": "<库名> 修复验证"},
  "cases": [
    {"id": "FX-001", "title": "<验证点标题>",
     "related": ["<关联的问题/用例 key，如 C03-M01-P01-005 或 F-01-01>"],
     "steps": [{"action": "<操作>", "checkpoint": "<检查点>"}],
     "expected_result": "<预期结果>"}
  ]
}
`
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="test-cases-template.json"`)
	_, _ = w.Write([]byte(tpl))
}

// suiteCounts GET /api/test-suites/counts（批次下拉条数标注，一次返回全量；可见集过滤）。
func (s *Server) suiteCounts(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.st.TestSuiteCounts(r.Context(), sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}
