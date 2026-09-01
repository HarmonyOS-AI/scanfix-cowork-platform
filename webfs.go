// Package webui 内嵌前端静态资源（HTML/CSS/JS）。
package webui

import "embed"

//go:embed all:web
var Files embed.FS

// OpenAPISpec 内嵌 OpenAPI 3.0 规范，供 /api/openapi.yaml 与 /api/docs 在线文档使用。
//
//go:embed docs/openapi.yaml
var OpenAPISpec []byte
