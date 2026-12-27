# Proposal

## Why

当前面板只管理 Mihomo 核心与规则，浏览器/系统需要手动逐项配置代理，无法通过 PAC（Proxy Auto-Config）自动区分直连与代理流量。面板已经维护了完整的订阅规则与 `mixed-port`，具备直接对外提供 PAC 文件的数据基础；新增 PAC 能力可以让遵循系统代理设置的客户端自动完成直连/代理切换，同时继续复用 Mihomo 的规则分流能力。

## What Changes

- 新增公开端点 `GET /pac`，复用面板管理端口（默认 7000），默认开启、免登录、无需新增配置项或数据库表
- 根据当前激活订阅合并后的规则动态生成 ES5 兼容的 PAC 脚本：
  - 仅解析域名类规则（`DOMAIN`、`DOMAIN-SUFFIX`、`DOMAIN-KEYWORD`、`DOMAIN-REGEX`），忽略 IP/GEO/规则集等依赖 DNS 或外部数据的规则
  - 按规则原始顺序匹配，仅当首个命中规则的策略为 `DIRECT` 时返回 `DIRECT`
  - 其余情况统一返回 `PROXY <请求 Host>:<mixed-port>`，由 Mihomo 继续完成精确分流（包括代理组与 `REJECT`）
  - 内置本地/回环/私有地址直连，避免局域网访问和代理回环
- 增加生成结果的生命周期管理：
  - 服务端按数据指纹缓存编译后的规则，配置/订阅/规则变化后自动失效
  - 响应携带 `Cache-Control: no-cache` 与基于内容哈希的 `ETag`，支持 `If-None-Match` 返回 304
  - 无激活订阅或合并失败时降级为最小 PAC，不返回错误导致客户端解析失败
  - 生成过程不依赖 Mihomo 核心运行状态，不写入磁盘文件
- 设置页新增只读「PAC 自动配置」卡片：展示 `http://<当前访问地址>/pac`、复制地址、预览生成内容与使用提示，不提供表单配置或保存操作

## Capabilities

### New Capabilities

- `pac-auto-config`: PAC 自动配置文件的公开访问端点、基于当前生效规则的直连判定生成、客户端缓存与异常降级，以及设置页只读入口

### Modified Capabilities

（无）

## Impact

- **后端新增/修改**：
  - `server/internal/service/pac.go`：PAC 规则编译、渲染、指纹缓存、降级逻辑
  - `server/internal/handler/pac.go`：`GET /pac` 响应、Host/端口解析、ETag/304
  - `server/cmd/server/main.go`：注册免登录的 `/pac` 路由
  - 测试：`server/internal/service/pac_test.go`（规则匹配、顺序、降级、缓存）、handler 层端点测试
- **前端修改**：
  - `web/src/pages/Settings.vue`：新增只读 PAC 配置卡片（复制地址、预览）
  - `web/vite.config.ts`：开发代理补充 `/pac`
- **不涉及**：数据库结构、`config` 表配置项、Mihomo 核心配置、新的监听端口、持久化 PAC 文件；`/pac` 不属于 `/api` 统一 JSON 响应体系
