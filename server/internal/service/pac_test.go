package service

import (
	"reflect"
	"strings"
	"testing"

	"clash-server/internal/config"
	"clash-server/internal/model"
	"clash-server/internal/repository"

	"github.com/dop251/goja"
)

func setupPACTest(t *testing.T) func() {
	t.Helper()
	cleanupDB := setupTestDB(t)

	coreRepo := repository.NewConfigRepository()
	if err := coreRepo.Set("core:mixed_port", "7891"); err != nil {
		t.Fatalf("设置 mixed_port 失败: %v", err)
	}
	config.InitCoreRepository(coreRepo)

	return func() {
		config.InitCoreRepository(nil)
		cleanupDB()
	}
}

func createPACSubscription(t *testing.T, content string) *model.Subscription {
	t.Helper()
	sub := &model.Subscription{
		Name:       "pac-test",
		SourceType: model.SourceTypeLocal,
		Content:    content,
		Active:     true,
	}
	if err := repository.NewSubscriptionRepository().Create(sub); err != nil {
		t.Fatalf("创建测试订阅失败: %v", err)
	}
	return sub
}

func executePAC(t *testing.T, script, host string) string {
	t.Helper()
	vm := goja.New()
	if _, err := vm.RunString(script); err != nil {
		t.Fatalf("PAC 脚本执行失败: %v", err)
	}
	fn, ok := goja.AssertFunction(vm.Get("FindProxyForURL"))
	if !ok {
		t.Fatalf("PAC 脚本缺少 FindProxyForURL 函数")
	}
	value, err := fn(goja.Undefined(), vm.ToValue("http://"+host+"/"), vm.ToValue(host))
	if err != nil {
		t.Fatalf("调用 FindProxyForURL 失败: %v", err)
	}
	result := value.String()
	if result != "DIRECT" && !strings.HasPrefix(result, "PROXY ") {
		t.Fatalf("FindProxyForURL 返回非法结果: %q", result)
	}
	return result
}

func TestPACRuleParsing(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		ok     bool
		want   pacRule
	}{
		{
			name: "DOMAIN 大写转小写",
			raw:  "DOMAIN,WWW.Example.com,DIRECT",
			ok:   true,
			want: pacRule{Kind: pacRuleDomain, Payload: "www.example.com", Direct: true},
		},
		{
			name: "DOMAIN-SUFFIX 去前导点",
			raw:  "DOMAIN-SUFFIX,.Example.com,ProxyGroup",
			ok:   true,
			want: pacRule{Kind: pacRuleDomainSuffix, Payload: "example.com", Direct: false},
		},
		{
			name: "DOMAIN-KEYWORD 带 no-resolve",
			raw:  "DOMAIN-KEYWORD,GoOgLe,DIRECT,no-resolve",
			ok:   true,
			want: pacRule{Kind: pacRuleDomainKeyword, Payload: "google", Direct: true},
		},
		{
			name: "DOMAIN-REGEX 保留含逗号正则",
			raw:  "DOMAIN-REGEX,^a,b$,DIRECT",
			ok:   true,
			want: pacRule{Kind: pacRuleDomainRegex, Payload: "^a,b$", Direct: true},
		},
		{
			name: "MATCH DIRECT",
			raw:  "MATCH,DIRECT",
			ok:   true,
			want: pacRule{Kind: pacRuleMatch, Direct: true},
		},
		{
			name: "MATCH 代理组",
			raw:  "MATCH,Proxy",
			ok:   true,
			want: pacRule{Kind: pacRuleMatch, Direct: false},
		},
		{name: "空规则", raw: "   ", ok: false},
		{name: "缺少字段", raw: "BROKEN", ok: false},
		{name: "不支持的规则类型", raw: "IP-CIDR,10.0.0.0/8,DIRECT", ok: false},
		{name: "空 payload", raw: "DOMAIN,,DIRECT", ok: false},
		{name: "空 target", raw: "DOMAIN,example.com,", ok: false},
		{name: "缺少 target", raw: "DOMAIN,example.com", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parsePACRule(tt.raw)
			if ok != tt.ok {
				t.Fatalf("parsePACRule(%q) ok = %v, want %v", tt.raw, ok, tt.ok)
			}
			if ok && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parsePACRule(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestPACScriptGeneration(t *testing.T) {
	rules := parsePACRules(map[string]interface{}{
		"rules": []interface{}{
			"DOMAIN,www.example.com,DIRECT",
			"DOMAIN-SUFFIX,example.org,DIRECT",
			"DOMAIN-KEYWORD,google,DIRECT",
			`DOMAIN-REGEX,^ad[0-9]+\.example\.net$,DIRECT`,
			`DOMAIN-REGEX,[invalid,DIRECT`,
			"DOMAIN,after-bad-regex.example,DIRECT",
			"IP-CIDR,8.8.8.0/24,DIRECT",
			"GEOIP,CN,DIRECT",
			"RULE-SET,cn,DIRECT",
			"IP-CIDR6,2001:db8::/32,DIRECT",
			"PROCESS-NAME,curl,DIRECT",
			"DOMAIN-SUFFIX,shadow.example,PROXY-GROUP",
			"DOMAIN-SUFFIX,shadow.example,DIRECT",
			"DOMAIN-SUFFIX,prefer.example,DIRECT",
			"DOMAIN-SUFFIX,prefer.example,PROXY-GROUP",
			"DOMAIN-SUFFIX,noresolve.example,DIRECT,no-resolve",
			"DOMAIN,reject.example.com,REJECT",
			"DOMAIN-KEYWORD,adserver,REJECT-DROP",
		},
	})

	result := renderPAC(rules, "192.168.1.10", 7891)
	const proxy = "PROXY 192.168.1.10:7891"

	// ES5 / 无 DNS 依赖约束
	for _, banned := range []string{"const ", "let ", "=>", "`", "?.", "??", "dnsResolve", "isResolvable", "isInNet", "new Set", "new Map"} {
		if strings.Contains(result.Script, banned) {
			t.Errorf("PAC 脚本不应包含 %q", banned)
		}
	}
	if !strings.Contains(result.Script, "FindProxyForURL") {
		t.Fatalf("PAC 脚本缺少 FindProxyForURL 函数")
	}

	cases := []struct {
		host string
		want string
	}{
		// 规则匹配
		{"www.example.com", "DIRECT"},
		{"WWW.EXAMPLE.COM.", "DIRECT"},
		{"example.org", "DIRECT"},
		{"sub.example.org", "DIRECT"},
		{"notexample.org", proxy},
		{"www.google.com", "DIRECT"},
		{"fi.google.cn", "DIRECT"},
		{"ad12.example.net", "DIRECT"},
		{"ad.example.net", proxy},
		{"after-bad-regex.example", "DIRECT"},
		// 忽略不支持类型: 公网 IP 不受 IP-CIDR DIRECT 影响
		{"8.8.8.8", proxy},
		// 首次匹配顺序
		{"shadow.example", proxy},
		{"a.shadow.example", proxy},
		{"prefer.example", "DIRECT"},
		{"x.prefer.example", "DIRECT"},
		{"noresolve.example", "DIRECT"},
		// 非 DIRECT 策略交给代理
		{"reject.example.com", proxy},
		{"adserver.foo.com", proxy},
		{"unmatched.example", proxy},
		// 本地与私有地址内置直连
		{"localhost", "DIRECT"},
		{"nas", "DIRECT"},
		{"printer.local", "DIRECT"},
		{"127.0.0.1", "DIRECT"},
		{"10.1.2.3", "DIRECT"},
		{"172.16.0.1", "DIRECT"},
		{"172.31.255.1", "DIRECT"},
		{"192.168.1.1", "DIRECT"},
		{"169.254.1.1", "DIRECT"},
		{"100.64.0.1", "DIRECT"},
		{"::1", "DIRECT"},
		{"fc00::1", "DIRECT"},
		{"fe80::1", "DIRECT"},
		{"172.32.0.1", proxy},
		{"223.5.5.5", proxy},
		{"2001:4860:4860::8888", proxy},
	}

	for _, tc := range cases {
		t.Run(tc.host, func(t *testing.T) {
			if got := executePAC(t, result.Script, tc.host); got != tc.want {
				t.Errorf("host %q = %q, want %q", tc.host, got, tc.want)
			}
		})
	}
}

func TestPACMatchRules(t *testing.T) {
	tests := []struct {
		name  string
		rules []interface{}
		host  string
		want  string
	}{
		{
			name:  "MATCH DIRECT",
			rules: []interface{}{"DOMAIN,direct.example,DIRECT", "MATCH,DIRECT"},
			host:  "unmatched.example",
			want:  "DIRECT",
		},
		{
			name:  "MATCH 代理组",
			rules: []interface{}{"DOMAIN,direct.example,DIRECT", "MATCH,PROXY-GROUP"},
			host:  "unmatched.example",
			want:  "PROXY 192.168.1.10:7891",
		},
		{
			name:  "无 MATCH 默认代理",
			rules: []interface{}{"DOMAIN,direct.example,DIRECT"},
			host:  "unmatched.example",
			want:  "PROXY 192.168.1.10:7891",
		},
		{
			name:  "空规则默认代理",
			rules: []interface{}{},
			host:  "example.com",
			want:  "PROXY 192.168.1.10:7891",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := parsePACRules(map[string]interface{}{"rules": tt.rules})
			result := renderPAC(rules, "192.168.1.10", 7891)
			if got := executePAC(t, result.Script, tt.host); got != tt.want {
				t.Errorf("host %q = %q, want %q", tt.host, got, tt.want)
			}
		})
	}
}

func TestPACRenderHostAndETag(t *testing.T) {
	rules := parsePACRules(map[string]interface{}{
		"rules": []interface{}{"DOMAIN,direct.example,DIRECT"},
	})

	base := renderPAC(rules, "192.168.1.10", 7891)
	same := renderPAC(rules, "192.168.1.10", 7891)
	if base.ETag == "" || base.ETag != same.ETag || base.Script != same.Script {
		t.Fatalf("相同输入应生成相同脚本与 ETag")
	}
	if !strings.HasPrefix(base.ETag, `"`) || !strings.HasSuffix(base.ETag, `"`) {
		t.Errorf("ETag 应为带引号的不透明字符串, 实际 %q", base.ETag)
	}

	otherHost := renderPAC(rules, "192.168.1.11", 7891)
	if otherHost.ETag == base.ETag {
		t.Errorf("代理主机变化后 ETag 应变化")
	}
	if !strings.Contains(otherHost.Script, `"PROXY 192.168.1.11:7891"`) {
		t.Errorf("脚本应包含新代理地址")
	}
	if got := executePAC(t, otherHost.Script, "unmatched.example"); got != "PROXY 192.168.1.11:7891" {
		t.Errorf("新主机脚本返回值 = %q", got)
	}

	otherPort := renderPAC(rules, "192.168.1.10", 7892)
	if otherPort.ETag == base.ETag {
		t.Errorf("mixed_port 变化后 ETag 应变化")
	}
	if got := executePAC(t, otherPort.Script, "unmatched.example"); got != "PROXY 192.168.1.10:7892" {
		t.Errorf("新端口脚本返回值 = %q", got)
	}

	ipv6 := renderPAC(rules, "::1", 7891)
	if !strings.Contains(ipv6.Script, `"PROXY [::1]:7891"`) {
		t.Errorf("IPv6 主机应使用方括号, 实际脚本未找到 [::1]:7891")
	}
	ipv6Bracketed := renderPAC(rules, "[::1]", 7891)
	if ipv6Bracketed.ETag != ipv6.ETag {
		t.Errorf("带/不带方括号的 IPv6 主机应生成相同脚本")
	}
}

func TestPACServiceCacheAndFallback(t *testing.T) {
	cleanup := setupPACTest(t)
	defer cleanup()

	sub := createPACSubscription(t, `proxies: []
rules:
  - DOMAIN-SUFFIX,cache.example,DIRECT
  - MATCH,PROXY-GROUP
`)
	svc := NewPacService()

	first := svc.Render("192.168.1.10")
	if svc.compileCount != 1 {
		t.Fatalf("首次请求应编译一次, 实际 %d", svc.compileCount)
	}
	if got := executePAC(t, first.Script, "www.cache.example"); got != "DIRECT" {
		t.Errorf("cache.example 应直连, 实际 %q", got)
	}
	if got := executePAC(t, first.Script, "other.example"); got != "PROXY 192.168.1.10:7891" {
		t.Errorf("未知域名应走代理, 实际 %q", got)
	}

	// 未变化时复用缓存
	again := svc.Render("192.168.1.10")
	if again.ETag != first.ETag || again.Script != first.Script {
		t.Errorf("未变化时脚本与 ETag 应保持一致")
	}
	if svc.compileCount != 1 {
		t.Errorf("未变化时不应重新编译, 实际编译次数 %d", svc.compileCount)
	}

	// Host 变化只影响渲染, 不重新编译规则
	otherHost := svc.Render("192.168.1.20")
	if otherHost.ETag == first.ETag {
		t.Errorf("Host 变化后 ETag 应变化")
	}
	if got := executePAC(t, otherHost.Script, "other.example"); got != "PROXY 192.168.1.20:7891" {
		t.Errorf("Host 变化后代理地址应更新, 实际 %q", got)
	}
	if svc.compileCount != 1 {
		t.Errorf("仅 Host 变化不应重新编译规则, 实际 %d", svc.compileCount)
	}

	// mixed-port 变化只影响渲染
	coreRepo := repository.NewConfigRepository()
	if err := coreRepo.Set("core:mixed_port", "7892"); err != nil {
		t.Fatalf("更新 mixed_port 失败: %v", err)
	}
	newPort := svc.Render("192.168.1.10")
	if newPort.ETag == first.ETag {
		t.Errorf("mixed_port 变化后 ETag 应变化")
	}
	if got := executePAC(t, newPort.Script, "other.example"); got != "PROXY 192.168.1.10:7892" {
		t.Errorf("mixed_port 变化后代理端口应更新, 实际 %q", got)
	}
	if svc.compileCount != 1 {
		t.Errorf("仅端口变化不应重新编译规则, 实际 %d", svc.compileCount)
	}

	// 更新订阅内容后重新编译
	subRepo := repository.NewSubscriptionRepository()
	loaded, err := subRepo.GetActive()
	if err != nil {
		t.Fatalf("读取激活订阅失败: %v", err)
	}
	loaded.Content = `proxies: []
rules:
  - DOMAIN-SUFFIX,cache.example,DIRECT
  - DOMAIN-SUFFIX,new.example,DIRECT
  - MATCH,PROXY-GROUP
`
	if err := subRepo.Update(loaded); err != nil {
		t.Fatalf("更新订阅失败: %v", err)
	}
	afterSubUpdate := svc.Render("192.168.1.10")
	if svc.compileCount != 2 {
		t.Errorf("订阅更新后应重新编译, 实际编译次数 %d", svc.compileCount)
	}
	if afterSubUpdate.ETag == newPort.ETag {
		t.Errorf("订阅规则变化后 ETag 应变化")
	}
	if got := executePAC(t, afterSubUpdate.Script, "www.new.example"); got != "DIRECT" {
		t.Errorf("新增直连规则应生效, 实际 %q", got)
	}

	// 自定义配置更新后重新编译
	customRepo := repository.NewCustomizationRepository()
	if err := customRepo.Upsert(&model.SubscriptionCustomization{
		SubscriptionID: sub.ID,
		RuleInsert:     "- DOMAIN-SUFFIX,extra.example,DIRECT",
	}); err != nil {
		t.Fatalf("保存自定义配置失败: %v", err)
	}
	afterCustom := svc.Render("192.168.1.10")
	if svc.compileCount != 3 {
		t.Errorf("自定义配置新增后应重新编译, 实际编译次数 %d", svc.compileCount)
	}
	if afterCustom.ETag == afterSubUpdate.ETag {
		t.Errorf("自定义配置变化后 ETag 应变化")
	}
	if got := executePAC(t, afterCustom.Script, "www.extra.example"); got != "DIRECT" {
		t.Errorf("自定义追加规则应生效, 实际 %q", got)
	}

	if err := customRepo.Upsert(&model.SubscriptionCustomization{
		SubscriptionID: sub.ID,
		RuleInsert:     "- DOMAIN-SUFFIX,extra2.example,DIRECT",
	}); err != nil {
		t.Fatalf("更新自定义配置失败: %v", err)
	}
	afterCustomUpdate := svc.Render("192.168.1.10")
	if svc.compileCount != 4 {
		t.Errorf("自定义配置更新后应重新编译, 实际编译次数 %d", svc.compileCount)
	}
	if afterCustomUpdate.ETag == afterCustom.ETag {
		t.Errorf("自定义配置更新后 ETag 应变化")
	}
	if got := executePAC(t, afterCustomUpdate.Script, "www.extra2.example"); got != "DIRECT" {
		t.Errorf("更新后的自定义规则应生效, 实际 %q", got)
	}
	if got := executePAC(t, afterCustomUpdate.Script, "www.extra.example"); got != "PROXY 192.168.1.10:7892" {
		t.Errorf("旧自定义规则应失效, 实际 %q", got)
	}
}

func TestPACServiceFallback(t *testing.T) {
	t.Run("无激活订阅返回最小 PAC", func(t *testing.T) {
		cleanup := setupPACTest(t)
		defer cleanup()

		svc := NewPacService()
		result := svc.Render("10.0.0.5")
		if svc.compileCount != 1 {
			t.Errorf("首次请求应编译一次, 实际 %d", svc.compileCount)
		}
		if !strings.Contains(result.Script, "var R=[],") {
			t.Errorf("无激活订阅应生成空规则的最小 PAC")
		}
		if got := executePAC(t, result.Script, "localhost"); got != "DIRECT" {
			t.Errorf("localhost 应直连, 实际 %q", got)
		}
		if got := executePAC(t, result.Script, "example.com"); got != "PROXY 10.0.0.5:7891" {
			t.Errorf("无订阅时其他域名应走代理, 实际 %q", got)
		}
	})

	t.Run("合并失败降级为最小 PAC 并缓存", func(t *testing.T) {
		cleanup := setupPACTest(t)
		defer cleanup()

		createPACSubscription(t, "proxies: [unclosed")
		svc := NewPacService()

		result := svc.Render("10.0.0.6")
		if svc.compileCount != 1 {
			t.Errorf("首次请求应编译一次, 实际 %d", svc.compileCount)
		}
		if svc.lastErrorLog.IsZero() {
			t.Errorf("合并失败应记录错误日志时间")
		}
		if got := executePAC(t, result.Script, "example.com"); got != "PROXY 10.0.0.6:7891" {
			t.Errorf("降级 PAC 应让其他域名走代理, 实际 %q", got)
		}
		if got := executePAC(t, result.Script, "192.168.1.1"); got != "DIRECT" {
			t.Errorf("降级 PAC 仍应保持本地直连, 实际 %q", got)
		}

		// 相同指纹复用降级结果, 不反复合并
		again := svc.Render("10.0.0.6")
		if again.ETag != result.ETag {
			t.Errorf("降级 PAC 内容应稳定")
		}
		if svc.compileCount != 1 {
			t.Errorf("相同指纹不应重复合并, 实际编译次数 %d", svc.compileCount)
		}
	})
}
