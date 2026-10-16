package api

import "net/http"

// serveOpenAPISpec 返回内嵌的 OpenAPI 规范（YAML）。
func (s *Server) serveOpenAPISpec(w http.ResponseWriter, r *http.Request) {
	if len(s.openapiSpec) == 0 {
		writeErr(w, 404, "未内嵌 OpenAPI 规范")
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	_, _ = w.Write(s.openapiSpec)
}

// serveDocs 返回 Swagger UI 页面，从同源 /api/openapi.yaml 加载规范。
// Swagger UI 资源已本地化到 web/vendor/（go:embed 同源服务，免 CDN 依赖与内网慢加载）。
func (s *Server) serveDocs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(swaggerUIHTML))
}

const swaggerUIHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>scanfix API 文档</title>
  <link rel="stylesheet" href="/vendor/swagger-ui.min.css">
  <style>body { margin: 0; } .topbar { display: none; }</style>
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="/vendor/swagger-ui-bundle.min.js"></script>
  <script>
    window.onload = function () {
      window.ui = SwaggerUIBundle({
        url: 'openapi.yaml',
        dom_id: '#swagger-ui',
        deepLinking: true,
        presets: [SwaggerUIBundle.presets.apis],
        layout: 'BaseLayout'
      });
    };
  </script>
</body>
</html>`
