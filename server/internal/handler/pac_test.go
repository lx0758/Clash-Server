package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"clash-server/internal/config"
	"clash-server/internal/model"
	"clash-server/internal/repository"

	"github.com/gin-gonic/gin"
)

func TestPACHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oldDB := model.DB
	if err := model.InitDB(":memory:"); err != nil {
		t.Fatalf("初始化测试数据库失败: %v", err)
	}
	t.Cleanup(func() {
		config.InitCoreRepository(nil)
		model.DB = oldDB
	})

	coreRepo := repository.NewConfigRepository()
	if err := coreRepo.Set("core:mixed_port", "7891"); err != nil {
		t.Fatalf("设置 mixed_port 失败: %v", err)
	}
	config.InitCoreRepository(coreRepo)

	subRepo := repository.NewSubscriptionRepository()
	sub := &model.Subscription{
		Name:       "handler-test",
		SourceType: model.SourceTypeLocal,
		Active:     true,
		Content: `proxies: []
rules:
  - DOMAIN-SUFFIX,direct.example,DIRECT
  - DOMAIN-SUFFIX,proxy.example,PROXY
`,
	}
	if err := subRepo.Create(sub); err != nil {
		t.Fatalf("创建测试订阅失败: %v", err)
	}

	router := gin.New()
	pacHandler := NewPACHandler()
	router.GET("/pac", pacHandler.Serve)

	doGet := func(host, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/pac", nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// 首次请求: 返回 200、PAC MIME、缓存控制头和内容
	first := doGet("192.168.1.10:7000", "")
	if first.Code != http.StatusOK {
		t.Fatalf("首次请求状态码 = %d, want 200", first.Code)
	}
	if got := first.Header().Get("Content-Type"); got != pacContentType {
		t.Errorf("Content-Type = %q, want %q", got, pacContentType)
	}
	if got := first.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	etag := first.Header().Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("ETag 应存在且带引号, 实际 %q", etag)
	}
	body := first.Body.String()
	if !strings.Contains(body, "FindProxyForURL") {
		t.Errorf("响应体应包含 FindProxyForURL")
	}
	if !strings.Contains(body, `"PROXY 192.168.1.10:7891"`) {
		t.Errorf("响应体应使用请求 Host 与 mixed-port 生成代理地址")
	}

	// 携带相同 ETag 返回 304 且无响应体
	notModified := doGet("192.168.1.10:7000", etag)
	if notModified.Code != http.StatusNotModified {
		t.Errorf("相同 ETag 状态码 = %d, want 304", notModified.Code)
	}
	if notModified.Body.Len() != 0 {
		t.Errorf("304 响应体应为空, 实际 %d 字节", notModified.Body.Len())
	}

	// 不同 Host 使用不同代理地址和 ETag
	otherHost := doGet("example.com:7000", "")
	if otherHost.Code != http.StatusOK {
		t.Fatalf("其他 Host 请求状态码 = %d, want 200", otherHost.Code)
	}
	if otherHost.Header().Get("ETag") == etag {
		t.Errorf("Host 变化后 ETag 应变化")
	}
	if !strings.Contains(otherHost.Body.String(), `"PROXY example.com:7891"`) {
		t.Errorf("Host 变化后代理地址应更新")
	}

	// IPv6 Host 加方括号
	ipv6 := doGet("[::1]:7000", "")
	if ipv6.Code != http.StatusOK {
		t.Fatalf("IPv6 Host 请求状态码 = %d, want 200", ipv6.Code)
	}
	if !strings.Contains(ipv6.Body.String(), `"PROXY [::1]:7891"`) {
		t.Errorf("IPv6 Host 代理地址应带方括号")
	}

	// 订阅规则变化后 ETag 变化并返回新脚本
	loaded, err := subRepo.GetActive()
	if err != nil {
		t.Fatalf("读取激活订阅失败: %v", err)
	}
	loaded.Content += "  - DOMAIN-SUFFIX,new.example,DIRECT\n"
	if err := subRepo.Update(loaded); err != nil {
		t.Fatalf("更新订阅失败: %v", err)
	}
	updated := doGet("192.168.1.10:7000", etag)
	if updated.Code != http.StatusOK {
		t.Fatalf("规则变化后状态码 = %d, want 200", updated.Code)
	}
	if updated.Header().Get("ETag") == etag {
		t.Errorf("规则变化后 ETag 应变化")
	}
	if !strings.Contains(updated.Body.String(), "new.example") {
		t.Errorf("规则变化后响应体应包含新规则")
	}

	// mixed-port 变化后代理端口与 ETag 变化
	if err := coreRepo.Set("core:mixed_port", "7892"); err != nil {
		t.Fatalf("更新 mixed_port 失败: %v", err)
	}
	newPort := doGet("192.168.1.10:7000", "")
	if newPort.Code != http.StatusOK {
		t.Fatalf("端口变化后状态码 = %d, want 200", newPort.Code)
	}
	if newPort.Header().Get("ETag") == updated.Header().Get("ETag") {
		t.Errorf("端口变化后 ETag 应变化")
	}
	if !strings.Contains(newPort.Body.String(), `"PROXY 192.168.1.10:7892"`) {
		t.Errorf("端口变化后代理端口应更新")
	}
}
