package handler

import (
	"net"
	"net/http"
	"strings"

	"clash-server/internal/service"

	"github.com/gin-gonic/gin"
)

const pacContentType = "application/x-ns-proxy-autoconfig"

// PACHandler 提供免登录的 PAC 自动配置文件。
type PACHandler struct {
	pacService *service.PacService
}

func NewPACHandler() *PACHandler {
	return &PACHandler{
		pacService: service.NewPacService(),
	}
}

// Serve 处理 GET /pac: 根据请求 Host 与当前 mixed-port 动态生成 PAC 脚本。
func (h *PACHandler) Serve(c *gin.Context) {
	result := h.pacService.Render(extractPACProxyHost(c.Request.Host))

	c.Header("Cache-Control", "no-cache")
	c.Header("ETag", result.ETag)

	if etagMatches(c.GetHeader("If-None-Match"), result.ETag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.Data(http.StatusOK, pacContentType, []byte(result.Script))
}

func extractPACProxyHost(rawHost string) string {
	host := strings.TrimSpace(rawHost)
	if host == "" {
		return ""
	}
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host
}

func etagMatches(ifNoneMatch, etag string) bool {
	for _, part := range strings.Split(ifNoneMatch, ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "" {
			continue
		}
		if candidate == "*" {
			return true
		}
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == etag {
			return true
		}
	}
	return false
}
