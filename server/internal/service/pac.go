package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"clash-server/internal/config"
	"clash-server/internal/repository"
)

const (
	pacRuleDomain        = "DOMAIN"
	pacRuleDomainSuffix  = "DOMAIN-SUFFIX"
	pacRuleDomainKeyword = "DOMAIN-KEYWORD"
	pacRuleDomainRegex   = "DOMAIN-REGEX"
	pacRuleMatch         = "MATCH"
)

// pacRule 是编译后的 PAC 判定规则。
//
// 只需保留 DIRECT 与非 DIRECT 的二元结果：PAC 命中的 DIRECT 规则返回直连,
// 其余情况交给 Mihomo 混合端口继续分流。
type pacRule struct {
	Kind    string
	Payload string
	Direct  bool
}

type pacJSRule struct {
	T string `json:"t"`
	P string `json:"p"`
	D bool   `json:"d"`
}

type pacCache struct {
	fingerprint string
	rules       []pacRule
}

// PACResult 是渲染后的 PAC 脚本及其内容摘要。
type PACResult struct {
	Script string
	ETag   string
}

// PacService 负责从当前生效规则生成 PAC 脚本。
//
// 只缓存编译后的规则列表; 每次请求渲染时再拼接请求 Host 与 mixed-port,
// 因此规则更新与端口/主机变化都能即时反映。
type PacService struct {
	mu                sync.RWMutex
	cache             *pacCache
	merger            *MergerService
	subRepo           *repository.SubscriptionRepository
	customizationRepo *repository.CustomizationRepository
	lastErrorLog      time.Time
	compileCount      int
}

func NewPacService() *PacService {
	return &PacService{
		merger:            NewMergerService(),
		subRepo:           repository.NewSubscriptionRepository(),
		customizationRepo: repository.NewCustomizationRepository(),
	}
}

// Render 根据代理主机与当前核心 mixed-port 生成 PAC 脚本与 ETag。
func (s *PacService) Render(proxyHost string) PACResult {
	rules := s.rules()
	mixedPort := config.GetCoreConfig().MixedPort
	if mixedPort <= 0 || mixedPort > 65535 {
		mixedPort = config.DefaultCoreConfig().MixedPort
	}
	return renderPAC(rules, proxyHost, mixedPort)
}

// rules 返回缓存中的编译规则, 指纹变化时重新合并配置并编译。
func (s *PacService) rules() []pacRule {
	fp := s.fingerprint()

	s.mu.RLock()
	if s.cache != nil && s.cache.fingerprint == fp {
		rules := s.cache.rules
		s.mu.RUnlock()
		return rules
	}
	s.mu.RUnlock()

	rules, err := s.compileRules()
	if err != nil {
		s.logCompileError(err)
		// 合并失败时返回最小 PAC: 本地/私有地址直连, 其余交给代理。
		rules = nil
	}

	s.mu.Lock()
	s.cache = &pacCache{fingerprint: fp, rules: rules}
	s.compileCount++
	s.mu.Unlock()
	return rules
}

func (s *PacService) compileRules() ([]pacRule, error) {
	cfg, err := s.merger.Merge()
	if err != nil {
		return nil, err
	}
	return parsePACRules(cfg), nil
}

func (s *PacService) fingerprint() string {
	sub, err := s.subRepo.GetActive()
	if err != nil || sub == nil {
		return "no-active-subscription"
	}
	fp := fmt.Sprintf("sub:%d:%d", sub.ID, sub.UpdatedAt.UnixNano())
	if customization, err := s.customizationRepo.FindBySubscriptionID(sub.ID); err == nil && customization != nil {
		fp += fmt.Sprintf(";custom:%d:%d", customization.ID, customization.UpdatedAt.UnixNano())
	}
	return fp
}

func (s *PacService) logCompileError(err error) {
	now := time.Now()
	s.mu.Lock()
	if !s.lastErrorLog.IsZero() && now.Sub(s.lastErrorLog) < time.Minute {
		s.mu.Unlock()
		return
	}
	s.lastErrorLog = now
	s.mu.Unlock()
	log.Printf("[PAC] 合并配置失败，降级为最小 PAC: %v", err)
}

func parsePACRules(cfg map[string]interface{}) []pacRule {
	if cfg == nil {
		return nil
	}
	rawRules, ok := cfg["rules"]
	if !ok || rawRules == nil {
		return nil
	}

	var rules []pacRule
	switch list := rawRules.(type) {
	case []interface{}:
		for _, item := range list {
			str, ok := item.(string)
			if !ok {
				continue
			}
			if rule, ok := parsePACRule(str); ok {
				rules = append(rules, rule)
			}
		}
	case []string:
		for _, str := range list {
			if rule, ok := parsePACRule(str); ok {
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

// parsePACRule 解析单条规则。
//
// 规则格式: TYPE,PAYLOAD,TARGET[,no-resolve] (MATCH 为 MATCH,TARGET)。
// 通过首/末逗号拆分, 允许正则 payload 中包含逗号; 非法规则跳过。
func parsePACRule(raw string) (pacRule, bool) {
	line := strings.TrimSpace(raw)
	if line == "" {
		return pacRule{}, false
	}

	// 去掉可选的 no-resolve 尾缀, 避免被当作策略字段。
	if idx := strings.LastIndex(line, ","); idx >= 0 {
		if strings.EqualFold(strings.TrimSpace(line[idx+1:]), "no-resolve") {
			line = strings.TrimSpace(line[:idx])
		}
	}

	first := strings.Index(line, ",")
	if first < 0 {
		return pacRule{}, false
	}
	kind := strings.ToUpper(strings.TrimSpace(line[:first]))
	rest := strings.TrimSpace(line[first+1:])
	if rest == "" {
		return pacRule{}, false
	}

	if kind == pacRuleMatch {
		target := strings.TrimSpace(rest)
		if target == "" {
			return pacRule{}, false
		}
		return pacRule{Kind: kind, Direct: strings.EqualFold(target, "DIRECT")}, true
	}

	switch kind {
	case pacRuleDomain, pacRuleDomainSuffix, pacRuleDomainKeyword, pacRuleDomainRegex:
	default:
		return pacRule{}, false
	}

	last := strings.LastIndex(rest, ",")
	if last < 0 {
		return pacRule{}, false
	}
	payload := strings.TrimSpace(rest[:last])
	target := strings.TrimSpace(rest[last+1:])
	if payload == "" || target == "" {
		return pacRule{}, false
	}

	switch kind {
	case pacRuleDomain, pacRuleDomainKeyword:
		payload = strings.ToLower(payload)
	case pacRuleDomainSuffix:
		payload = strings.TrimPrefix(strings.ToLower(payload), ".")
		if payload == "" {
			return pacRule{}, false
		}
	case pacRuleDomainRegex:
		// 保留正则原文, 由 PAC 引擎以忽略大小写方式编译。
	}

	return pacRule{
		Kind:    kind,
		Payload: payload,
		Direct:  strings.EqualFold(target, "DIRECT"),
	}, true
}

func normalizePACProxyHost(proxyHost string) string {
	host := strings.TrimSpace(proxyHost)
	if host == "" {
		return "127.0.0.1"
	}
	// 兼容误传带端口的主机, 但保留 IPv6 字面量 (如 ::1)。
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" {
		return "127.0.0.1"
	}
	return host
}

func renderPAC(rules []pacRule, proxyHost string, mixedPort int) PACResult {
	host := normalizePACProxyHost(proxyHost)
	proxyAddr := "PROXY " + net.JoinHostPort(host, strconv.Itoa(mixedPort))

	jsRules := make([]pacJSRule, 0, len(rules))
	for _, rule := range rules {
		jsRules = append(jsRules, pacJSRule{
			T: rule.Kind,
			P: rule.Payload,
			D: rule.Direct,
		})
	}
	rulesJSON, _ := json.Marshal(jsRules)
	proxyJSON, _ := json.Marshal(proxyAddr)

	hasRegex := false
	for _, rule := range rules {
		if rule.Kind == pacRuleDomainRegex {
			hasRegex = true
			break
		}
	}
	regexInit := ""
	if hasRegex {
		regexInit = `(function(){for(var i=0;i<R.length;i++)if(R[i].t=="DOMAIN-REGEX"){try{X[i]=new RegExp(R[i].p,"i")}catch(e){X[i]=null}}})();`
	}

	script := strings.NewReplacer(
		"{{PAC_RULES}}", string(rulesJSON),
		"{{PAC_PROXY}}", string(proxyJSON),
		"{{PAC_REGEX_INIT}}", regexInit,
	).Replace(pacScriptTemplate)

	sum := sha256.Sum256([]byte(script))
	return PACResult{
		Script: script,
		ETag:   `"` + hex.EncodeToString(sum[:]) + `"`,
	}
}

const pacScriptTemplate = `// PAC generated by Clash Server: DIRECT rules only, other traffic uses Mihomo.
var R={{PAC_RULES}},P={{PAC_PROXY}},X=[];
{{PAC_REGEX_INIT}}
function E(s,x){return s.length>=x.length&&s.substring(s.length-x.length)===x}
function A(h){var a=h.split(".");if(a.length!==4)return 0;for(var i=0;i<4;i++){if(!/^\d{1,3}$/.test(a[i]))return 0;a[i]=parseInt(a[i],10);if(a[i]>255)return 0}return a[0]==10||a[0]==127||a[0]==0||a[0]==169&&a[1]==254||a[0]==172&&a[1]>=16&&a[1]<=31||a[0]==192&&a[1]==168||a[0]==100&&a[1]>=64&&a[1]<=127}
function B(h){if(h.indexOf(":")<0)return 0;var z=h.indexOf("%");if(z>=0)h=h.substring(0,z);if(h=="::1"||h=="0:0:0:0:0:0:0:1"||h=="::"||h=="0:0:0:0:0:0:0:0")return 1;if(h.substring(0,7)=="::ffff:")return A(h.substring(7));return h.substring(0,2)=="fc"||h.substring(0,2)=="fd"||/^fe[89ab]/.test(h)}
function L(h){return h=="localhost"||h.indexOf(".")<0&&h.indexOf(":")<0||E(h,".local")||A(h)||B(h)}
function FindProxyForURL(u,h){h=(""+h).toLowerCase();if(h.length>1&&h.charAt(h.length-1)==".")h=h.substring(0,h.length-1);if(L(h))return"DIRECT";for(var i=0;i<R.length;i++){var r=R[i],m=0;if(r.t=="MATCH")m=1;else if(r.t=="DOMAIN")m=h==r.p;else if(r.t=="DOMAIN-SUFFIX")m=h==r.p||E(h,"."+r.p);else if(r.t=="DOMAIN-KEYWORD")m=h.indexOf(r.p)>=0;else if(r.t=="DOMAIN-REGEX")m=X[i]?X[i].test(h):0;if(m)return r.d?"DIRECT":P}return P}
`
