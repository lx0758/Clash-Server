# Design

## Context

需求背景见 proposal.md。当前代码约束：

- 面板为 Go + Gin 单进程服务，监听 `0.0.0.0:7000`（`server/internal/config/config.go`），所有 `/api` 路由经 `AuthRequired` 登录校验
- 核心配置（含 `mixed-port`）保存在 `config` 表，通过 `config.GetCoreConfig()` 读取；核心不运行时该配置仍可读取
- 当前激活订阅及自定义规则通过 `MergerService.Merge()` 得到最终 YAML 配置（`rules` 为规则字符串数组），该方法在无激活订阅时返回最小配置，在订阅损坏或脚本执行失败时返回错误
- 订阅与自定义配置均有 `UpdatedAt` 时间戳（GORM `Model`），可用于缓存指纹
- 前端设置页为 `web/src/pages/Settings.vue`，请求工具统一走 `/api` 并期望 JSON 包装，不适合直接复用来拿 PAC 脚本
- 项目已依赖 goja，可用于测试中执行生成的 PAC 脚本

## Goals / Non-Goals

**Goals:**

- `/pac` 免登录可用、默认开启、无配置项、无数据库改动
- PAC 只输出直连判定：规则明确判定 `DIRECT` 的主机返回 `DIRECT`，其余全部指向 Mihomo 混合端口由其完成最终分流
- 生成的脚本兼容主流 PAC 引擎（ES5、无 DNS 依赖），文件体积小、生成快
- 规则/端口变化后自动生效，客户端缓存可校验，异常时始终返回合法 PAC

**Non-Goals:**

- 不实现 `/wpad.dat` 或 WPAD 自动发现
- 不提供 PAC 配置界面或持久化配置
- 不复刻 `IP-CIDR`、`GEOIP`、`GEOSITE`、`RULE-SET`、`PROCESS-*` 等规则
- 不做 PAC 在线测试评估器（给定 URL 返回结果的交互测试）

## Decisions

### D1: 单一公开端点 `GET /pac`，挂在面板端口，不进登录组

在 `main.go` 中直接注册 `r.GET("/pac", pacHandler.Serve)`，与 `/api` 保护组分离；无需新增监听端口、配置项或数据库表。不提供 `/wpad.dat`：手动配置 PAC URL 时路径无意义，而 WPAD 自动发现依赖 `wpad` 主机名解析与 80 端口，复用 7000 端口下无法直接生效，且存在 DNS 劫持风险。

- 备选（否决）：同时提供 `/wpad.dat` —— 仅多一个别名，不配合 DNS/80 端口无实际作用
- 备选（否决）：数据库保存 `pac:*` 配置与开关 —— 与"默认开启、少配置"目标冲突

### D2: 只输出 `DIRECT`，其余一律交给 Mihomo

编译规则时只保留 `DIRECT` 与非 `DIRECT` 的二元结果：

- 规则按合并后 `rules` 数组原始顺序保留，保持 first-match 语义；非 `DIRECT` 规则不能丢弃，否则会失去对后续 `DIRECT` 规则的遮蔽关系
- 命中规则时：策略为 `DIRECT`（忽略大小写）返回 `DIRECT`；其他策略（代理组、节点、`REJECT`、`REJECT-DROP` 等）返回 `PROXY <host>:<mixed-port>`
- `MATCH` 作为普通无条件规则按原位置保留；无匹配或不存在 `MATCH` 时默认返回 `PROXY`；因此 `MATCH,DIRECT` 自然对未命中主机返回 `DIRECT`
- 代理返回值不带 `; DIRECT` 兜底：代理不可用时应暴露故障，而不是静默直连造成流量绕过代理
- 不把规则策略名称、代理组选择逻辑复制到 PAC：Mihomo 仍是分流的唯一决策者，PAC 漏判的直连（如 `GEOIP,CN,DIRECT`）最多多经过一次本机混合端口，最终仍由 Mihomo 正确直连

- 备选（否决）：PAC 中完整复刻代理组/节点选择 —— PAC 无法表达且与核心配置重复
- 备选（否决）：返回 `PROXY host:port; DIRECT` —— 核心异常时静默直连，违背代理预期

### D3: 域名匹配子集 + 内置本地直连，全部纯字符串判断

支持规则类型与匹配方式：

| 类型 | 匹配实现 |
|---|---|
| `DOMAIN` | host 小写后全等 |
| `DOMAIN-SUFFIX` | `host == suffix` 或 `host` 以 `.`+`suffix` 结尾（保证域名边界） |
| `DOMAIN-KEYWORD` | `host` 包含预置小写关键字 |
| `DOMAIN-REGEX` | 脚本顶层 `new RegExp(pattern, "i")`，`try/catch` 失败置空跳过 |
| `MATCH` | 恒匹配，按其 `DIRECT` 与否返回 |

`IP-CIDR`、`IP-CIDR6`、`GEOIP`、`GEOSITE`、`RULE-SET`、`PROCESS-*` 等忽略，不调用 `dnsResolve`/`isResolve`/`isInNet`，避免 PAC 引擎 DNS 阻塞和 Chrome 20 个域名上限。

内置直连判断先于用户规则执行：`localhost`、单标签主机名（不含 `.` 且不含 `:`，避免误伤 IPv6 字面量）、`.local` 后缀；IPv4/IPv6 字面量的回环、私网、链路本地地址用纯字符串/网段解析判断。这样访问面板 LAN 地址、路由器、NAS 时不会被送进代理。

规则解析按"首逗号分类型、末尾去 `,no-resolve`、最后一个逗号分策略"处理，容忍 payload 中的逗号和尾缀；解析失败或空 payload 跳过，不影响其他规则。

- 备选（否决）：在 PAC 中用 `isInNet(host, ...)` 支持 IP 规则 —— 触发 DNS 查询、性能差且各引擎行为不一致
- 备选（否决）：展开 `GEOSITE`/`RULE-SET` 规则集 —— 增加下载、缓存、隐私与体积复杂度，与本次范围不符

### D4: 动态生成 + 编译结果指纹缓存 + ETag

服务端不落盘 PAC 文件，按请求动态渲染；只缓存"合并 + 编译后的规则列表"：

- 缓存指纹：激活订阅 `ID/UpdatedAt` + 对应自定义配置 `UpdatedAt`（无激活订阅为固定值）；指纹未命中时调用 `MergerService.Merge()` 重新合并并编译规则
- 由 `SubscriptionRepository.GetActive()` 与 `CustomizationRepository.FindBySubscriptionID()` 取指纹所需字段，避免命中缓存时仍执行 YAML 解析和 goja 脚本
- 每次请求根据 `Request.Host`（`net.SplitHostPort` 去端口，IPv6 保留并加方括号）与 `config.GetCoreConfig().MixedPort` 渲染最终脚本，成本仅为字符串拼接；Host/IPv6 变化无需重新编译规则
- `ETag` = 最终脚本内容的 SHA-256 摘要；`If-None-Match` 匹配返回 304，否则 200 并带完整脚本
- 响应头固定：`Content-Type: application/x-ns-proxy-autoconfig`、`Cache-Control: no-cache`、`ETag`
- 生成过程只依赖数据库与配置，不调用核心 API，核心停止时仍可访问

- 备选（否决）：生成静态 PAC 文件写入 `clash/` 目录 —— 需要失效与清理逻辑，且存在残留旧文件风险
- 备选（否决）：在订阅保存/刷新处主动失效缓存 —— 需要改动多个调用点，容易漏掉自定义配置与核心配置变更；指纹方案天然覆盖所有数据变更
- 备选（否决）：无缓存每次请求全量合并（含 goja 脚本） —— 浏览器/系统可能频繁拉取 PAC，重复执行脚本代价高

### D5: 异常降级为最小 PAC

无激活订阅或 `MergerService.Merge()` 失败（YAML 损坏、脚本报错）时，返回最小 PAC：本地/私有地址直连，其余返回 `PROXY host:mixed-port`。合并失败记录日志（做简单限频，避免持续刷屏），但 HTTP 仍返回 200 合法脚本。

- 备选（否决）：返回 500 或空响应 —— 客户端 PAC 解析失败会导致浏览器直连或无法上网，违背"PAC 只决定直连、其余交给代理"的容错思路
- 备选（否决）：失败时返回 404 —— 系统可能缓存失败结果或反复告警

### D6: 前端设置页只读卡片，直接 fetch `/pac` 预览

在 `Settings.vue` 增加只读「PAC 自动配置」卡片：

- 展示 `window.location.origin + '/pac'`，提供复制按钮
- "查看内容"使用原生 `fetch('/pac')` 获取纯文本预览（不走 `/api` axios 实例，避免 JSON 拦截器）；开发环境在 `vite.config.ts` 增加 `/pac` 代理到 `http://127.0.0.1:7000`
- 提示：PAC 根据当前激活订阅规则自动生成，仅域名类直连规则生效，其余流量交给 Mihomo 分流；局域网设备需开启核心"允许局域网"且代理由请求地址的 `mixed-port` 提供
- 无开关、无输入框、无保存按钮，`Settings.vue` 不新增 store 字段或 API 封装

- 备选（否决）：新增 `/api/pac/preview` 受保护接口 —— 与公开 `/pac` 内容相同，多一条接口和认证逻辑无收益

## Risks / Trade-offs

- [`RULE-SET`/`GEOIP`/`IP-CIDR` 等规则被忽略，若其位于某条域内直连规则之前且策略为非 `DIRECT`，PAC 可能对该域名返回 `DIRECT`，与 Mihomo 实际命中不一致] → 属于域名子集近似；绝大多数订阅的直连域名规则显式且前置，且 UI 明确提示仅域名类直连判定生效；后续可在需要时扩展域名规则集导入
- [部分系统/浏览器 PAC 缓存较激进，规则更新后仍使用旧脚本] → 服务端始终返回最新内容并配 `ETag` + `no-cache`；设置页提示重新应用 PAC 配置或重启客户端以刷新
- [通过反向代理/自定义域名访问面板时，PAC 中的代理主机取 `Host`，该域名需能解析到本服务并可访问 `mixed-port`] → 这是"复用管理端口自动适配"的固有假设；文档/UI 提示使用客户端可达的地址访问面板获取 PAC
- [核心 `allow-lan=false` 时局域网客户端拿到 PAC 也无法连接代理端口] → 设置页提示需开启"允许局域网"
- [`DOMAIN-REGEX` 中部分 JS 新正则语法（如 lookbehind）在旧 PAC 引擎不支持] → 脚本顶层 `try/catch` 编译失败即忽略该规则，不会导致整个 PAC 解析失败；生成测试覆盖非法正则
- [超大订阅的显式域名规则较多时脚本体积增大] → 只缓存编译结果且每请求仅拼接渲染；暂不设上限，后续可按需在 UI 展示体积或做规则去重
- [`/pac` 免登录暴露代理主机与端口] → 仅暴露已对局域网提供的代理入口，不含用户凭证；代理端口暴露范围仍由 `allow-lan` 与网络防火墙控制

## Migration Plan

无数据库迁移、无配置变更、无需重启核心。部署新版本前后端即可生效；回滚直接还原代码提交。验证方式：`curl -i http://127.0.0.1:7000/pac` 检查状态码、`Content-Type`、`ETag`、304，Docker/浏览器手动配置 PAC URL 验证直连与代理分流。
