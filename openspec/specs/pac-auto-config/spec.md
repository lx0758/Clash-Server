# pac-auto-config Specification

## Purpose

通过公开的 PAC（Proxy Auto-Config）端点，把当前生效配置中的直连域名判定提供给浏览器和系统网络设置，其余流量统一交给 Mihomo 混合端口继续分流。

## Requirements

### Requirement: PAC 公开端点

系统 SHALL 复用面板管理端口，默认开启且无需认证地提供 `GET /pac`，响应内容为 PAC JavaScript 脚本。

#### Scenario: 正常获取 PAC
- **WHEN** 客户端请求 `GET /pac`
- **THEN** 返回 HTTP 200
- **AND** 响应 `Content-Type` 为 `application/x-ns-proxy-autoconfig`
- **AND** 响应体是包含 `FindProxyForURL(url, host)` 函数的 JavaScript

#### Scenario: 免登录访问
- **WHEN** 未携带面板登录会话的客户端请求 `GET /pac`
- **THEN** 仍返回 HTTP 200 和 PAC 内容
- **AND** 不返回未认证业务错误

#### Scenario: 核心停止时仍可访问
- **WHEN** Mihomo 核心未运行
- **AND** 客户端请求 `GET /pac`
- **THEN** 仍返回 HTTP 200 和有效 PAC 内容
- **AND** PAC 生成不依赖核心 API 或核心进程状态

### Requirement: 代理地址推导

系统 SHALL 根据请求的 Host 和当前核心 `mixed-port` 生成 PAC 中的代理地址，使局域网客户端获得可达的代理主机与端口。

#### Scenario: 使用请求 Host 作为代理主机
- **WHEN** 客户端通过 `192.168.1.10:7000` 请求 `/pac`
- **THEN** 脚本中的代理地址使用 `192.168.1.10` 作为主机、当前 `mixed-port` 作为端口

#### Scenario: 排除请求中的端口
- **WHEN** 请求 `Host` 头为 `example.com:7000`
- **THEN** 脚本中代理主机为 `example.com`，不包含管理端口 `7000`

#### Scenario: IPv6 主机
- **WHEN** 请求 `Host` 为 `[::1]:7000`
- **THEN** 脚本中的代理地址主机使用方括号形式 `[::1]`

#### Scenario: 混合端口变化后自动更新
- **WHEN** 核心 `mixed-port` 配置发生变化后客户端再次请求 `/pac`
- **THEN** 脚本中的代理端口反映新的 `mixed-port`

### Requirement: 基于生效规则生成直连判定

系统 SHALL 使用当前激活订阅的合并结果（包含自定义插入/追加/移除规则、全局覆盖和脚本处理结果）生成直连判定，并保持规则自上而下的首次匹配语义。

#### Scenario: 命中首条 DIRECT 规则
- **WHEN** 目标主机首次命中的规则策略为 `DIRECT`
- **THEN** `FindProxyForURL` 返回 `DIRECT`

#### Scenario: 前序非直连规则遮蔽后续直连规则
- **WHEN** 目标主机同时匹配更靠前的代理组规则和更靠后的 `DIRECT` 规则
- **THEN** 按首次匹配语义返回指向混合端口的 `PROXY`
- **AND** 不返回 `DIRECT`

#### Scenario: 非直连目标交给代理分流
- **WHEN** 目标主机命中代理组、具体节点、`REJECT`、`REJECT-DROP` 或其他非 `DIRECT` 策略
- **THEN** `FindProxyForURL` 返回混合端口的 `PROXY` 地址
- **AND** 由 Mihomo 继续完成最终分流或拒绝

#### Scenario: 未命中任何直连规则
- **WHEN** 目标主机未命中任何直连判定
- **THEN** `FindProxyForURL` 返回混合端口的 `PROXY` 地址

#### Scenario: MATCH 为 DIRECT
- **WHEN** 规则列表末尾的 `MATCH` 策略为 `DIRECT`
- **AND** 目标主机未命中前面的任何直连或代理规则
- **THEN** `FindProxyForURL` 返回 `DIRECT`

#### Scenario: 使用合并后的自定义规则
- **WHEN** 激活订阅通过规则插入、规则追加或脚本后处理新增了 `DOMAIN-SUFFIX,...,DIRECT`
- **THEN** 生成的 PAC 对匹配域名返回 `DIRECT`

### Requirement: 域名规则匹配范围

系统 SHALL 支持将 `DOMAIN`、`DOMAIN-SUFFIX`、`DOMAIN-KEYWORD` 和 `DOMAIN-REGEX` 规则映射为 PAC 判定，并忽略依赖 DNS 解析或外部规则集的规则类型。

#### Scenario: DOMAIN 精确匹配
- **WHEN** 规则为 `DOMAIN,www.example.com,DIRECT`
- **THEN** 仅主机 `www.example.com`（不区分大小写）返回 `DIRECT`

#### Scenario: DOMAIN-SUFFIX 后缀匹配
- **WHEN** 规则为 `DOMAIN-SUFFIX,example.com,DIRECT`
- **THEN** `example.com` 及其子域名返回 `DIRECT`
- **AND** `notexample.com` 等非域名边界匹配不返回 `DIRECT`

#### Scenario: DOMAIN-KEYWORD 关键字匹配
- **WHEN** 规则为 `DOMAIN-KEYWORD,google,DIRECT`
- **THEN** 主机名包含 `google`（不区分大小写）时返回 `DIRECT`

#### Scenario: DOMAIN-REGEX 正则匹配
- **WHEN** 规则为 `DOMAIN-REGEX,^ad[0-9]+\\.example\\.com$,DIRECT`
- **THEN** 匹配正则的主机返回 `DIRECT`
- **AND** 无法编译的正则规则被忽略而不导致脚本解析失败

#### Scenario: 忽略 IP 与规则集类规则
- **WHEN** 规则为 `IP-CIDR`、`IP-CIDR6`、`GEOIP`、`GEOSITE`、`RULE-SET` 或 `PROCESS-*`
- **THEN** 生成 PAC 时忽略该规则，不使用 DNS 解析
- **AND** 不影响后续域名直连规则的匹配

#### Scenario: 规则带 no-resolve 尾缀
- **WHEN** 域名规则带有 `,no-resolve` 尾缀
- **THEN** 正确解析策略字段，不把 `no-resolve` 当作策略

### Requirement: 本地与私有地址直连

系统 SHALL 内置本地和私有网络地址的直连判定，避免访问本机、局域网设备或面板自身时被转发到代理。

#### Scenario: 本机与本地主机名
- **WHEN** 目标主机为 `localhost`、单标签主机名（不含点）或以 `.local` 结尾
- **THEN** `FindProxyForURL` 返回 `DIRECT`

#### Scenario: 回环与私有 IP 字面量
- **WHEN** 目标主机为回环地址（如 `127.0.0.1`、`::1`）或私有网段 IPv4/IPv6 字面量
- **THEN** `FindProxyForURL` 返回 `DIRECT`

### Requirement: PAC 脚本兼容性

系统 SHALL 生成兼容常见 PAC 引擎的脚本，避免语法不兼容或依赖 DNS 查询导致整个 PAC 文件失效。

#### Scenario: 使用 ES5 语法
- **WHEN** 系统生成 PAC 脚本
- **THEN** 脚本仅使用 ES5 兼容语法（如 `var`、普通函数声明、字符串方法）
- **AND** 不使用 `let`、`const`、箭头函数、模板字符串、可选链或 `Set`/`Map` 等 ES2015+ 特性

#### Scenario: 不触发 DNS 查询
- **WHEN** `FindProxyForURL` 执行判断
- **THEN** 不调用 `dnsResolve`、`isResolvable` 或对主机名调用 `isInNet`
- **AND** 判定仅基于主机名字符串与字面量判断完成

#### Scenario: 返回值格式合法
- **WHEN** `FindProxyForURL` 被调用
- **THEN** 返回值恒为 `DIRECT` 或 `PROXY <host>:<port>` 格式的字符串

### Requirement: 响应缓存与内容失效

系统 SHALL 为 PAC 响应提供可校验的缓存机制，并在规则或地址变化后返回最新内容。

#### Scenario: 内容未变化返回 304
- **WHEN** 客户端再次请求 `/pac` 并携带与当前内容匹配的 `If-None-Match`
- **THEN** 返回 HTTP 304 且无响应体

#### Scenario: 内容变化返回新内容
- **WHEN** 激活订阅、自定义规则或 `mixed-port` 发生变化后客户端请求 `/pac`
- **THEN** 返回 HTTP 200
- **AND** `ETag` 与变化前不同
- **AND** 响应体反映新的规则或代理端口

#### Scenario: 缓存控制头
- **WHEN** 客户端请求 `/pac`
- **THEN** 响应携带 `Cache-Control: no-cache` 与 `ETag` 头

#### Scenario: 无激活订阅时仍返回有效 PAC
- **WHEN** 当前没有激活订阅
- **THEN** 返回 HTTP 200 和最小 PAC 内容（本地直连，其余走代理）
- **AND** `ETag` 基于返回内容生成

#### Scenario: 合并失败时降级
- **WHEN** 激活订阅配置合并或脚本执行失败
- **THEN** 记录错误日志
- **AND** 返回 HTTP 200 和最小 PAC 内容，不返回错误页面或非法脚本

### Requirement: 设置页只读 PAC 入口

系统 SHALL 在设置页展示只读的 PAC 自动配置信息，方便用户复制使用，不提供可编辑的 PAC 配置项。

#### Scenario: 展示 PAC 地址
- **WHEN** 用户打开设置页
- **THEN** 页面展示基于当前访问地址的 `<协议>://<当前主机>:<管理端口>/pac`
- **AND** 提供复制地址按钮

#### Scenario: 预览生成内容
- **WHEN** 用户点击预览 PAC 内容
- **THEN** 页面展示当前 `/pac` 返回的脚本内容
- **AND** 提示规则仅对域名类直连判定生效、其余流量由 Mihomo 分流

#### Scenario: 不提供配置表单
- **WHEN** 用户查看设置页的 PAC 区域
- **THEN** 不存在启用开关、模式选择、主机/端口输入框或保存按钮
