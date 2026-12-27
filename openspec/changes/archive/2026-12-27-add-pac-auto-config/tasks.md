# Tasks

## 1. PAC 生成服务

- [x] 1.1 新增 `server/internal/service/pac.go`：实现规则解析（按首/末逗号拆分类型、平台与策略，去除 `,no-resolve` 尾缀）、支持 `DOMAIN`/`DOMAIN-SUFFIX`/`DOMAIN-KEYWORD`/`DOMAIN-REGEX`/`MATCH`、忽略不支持规则类型；验证：`go test ./internal/service -run TestPAC` 覆盖各规则类型、非法规则跳过、尾缀解析
- [x] 1.2 在 `pac.go` 实现 ES5 兼容脚本模板：内置本地/私有地址直连（`localhost`、单标签主机名、`.local`、回环/私网 IPv4/IPv6 字面量，注意 IPv6 字面量不误判为单标签主机）、按原顺序首匹配返回 `DIRECT` 或 `PROXY <host>:<mixed-port>`、`MATCH` 按原位置生效、默认 `PROXY`；验证：用 goja 执行生成脚本，断言无 `let/const/=>` 等 ES2015+ 语法，且本地地址、直连规则、前序代理规则遮蔽、未命中、`MATCH` 各场景返回值正确
- [x] 1.3 在 `pac.go` 实现规则编译缓存与降级：按激活订阅 `ID/UpdatedAt` + 自定义配置 `UpdatedAt` 计算指纹，未命中时调用 `MergerService.Merge()` 重新合并编译；无激活订阅或合并/脚本失败时返回最小 PAC 并记录限频错误日志；验证：单元测试模拟订阅更新/自定义配置更新后重新编译、未变化时复用缓存、坏配置返回最小 PAC
- [x] 1.4 在 `pac.go` 实现按请求渲染：根据传入主机（含 IPv6 方括号处理）与 `config.GetCoreConfig().MixedPort` 拼接最终脚本并计算 SHA-256 `ETag`；验证：单元测试覆盖 Host 变化、`mixed_port` 变化导致脚本与 ETag 变化

## 2. `/pac` HTTP 端点

- [x] 2.1 新增 `server/internal/handler/pac.go`：实现 `Serve`，从 `Request.Host` 解析代理主机（去端口、IPv6 加方括号），调用 PAC 服务；设置 `Content-Type: application/x-ns-proxy-autoconfig`、`Cache-Control: no-cache`、`ETag`，处理 `If-None-Match` 返回 304；验证：handler 单元测试覆盖首次 200、相同 ETag 返回 304 且空 body、ETag 变化返回 200
- [x] 2.2 在 `server/cmd/server/main.go` 注册免登录路由 `GET /pac`（位于 `/api` 保护组之外、`NoRoute` 兜底之前）；验证：启动服务后无 Cookie 请求 `curl -i http://127.0.0.1:7000/pac` 返回 200 且响应头正确
- [x] 2.3 线程安全与并发验证：确保持久缓存读写有互斥保护、并发请求 `/pac` 不产生数据竞争；验证：`go test -race ./internal/service ./internal/handler`

## 3. 设置页只读入口与文档

- [x] 3.1 在 `web/src/pages/Settings.vue` 新增只读「PAC 自动配置」卡片：展示 `window.location.origin + '/pac'`、复制地址按钮、「查看内容」弹窗（原生 `fetch('/pac')` 展示脚本）及使用提示（仅域名类直连规则生效、其余交给 Mihomo、局域网需开启允许局域网）；验证：`npm run build` 通过，页面无任何 PAC 输入框/开关/保存按钮
- [x] 3.2 在 `web/vite.config.ts` 的开发代理中增加 `/pac` → `http://127.0.0.1:7000`；验证：`npm run dev` 下点击预览可获取后端返回的 PAC 内容
- [x] 3.3 在 `README.md` 功能特性中补充 PAC 自动配置说明及访问地址 `/pac`；验证：文档中的地址与实际路由一致

## 4. 集成验证

- [x] 4.1 后端全量测试：`cd server && go test ./...` 全部通过
- [x] 4.2 前端构建：`cd web && npm run build` 通过
- [x] 4.3 端到端验证：配置带 `DOMAIN-SUFFIX,...,DIRECT` 与代理组规则的本地订阅并激活，`curl -i http://127.0.0.1:7000/pac` 获取脚本并用 node/goja 校验直连域名返回 `DIRECT`、代理域名返回 `PROXY <host>:<mixed-port>`、`ETag` 二次请求返回 304、修改订阅规则后 `ETag` 变化且脚本更新

## Workflow follow-up

- 实现并验证完成后归档 change，归档时同步 `pac-auto-config` 主规格。
