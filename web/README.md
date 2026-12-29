# CMDB Web

React 18 / TypeScript / Ant Design 5 / Cytoscape，使用同源 `/api/v1`，不依赖 CDN。构建产物保存在 `dist` 并由 Go `embed` 提供。

```sh
npm ci
npm run typecheck
npm run build
```

Node 18 可构建；Vite 固定为 6.4.4。普通用户启动 `cmdb serve` 后不需要 Node。Go 包提供 `Handler() http.Handler` 和 `Files() fs.FS`。SPA 回退明确排除 `/api`、`/mcp`、`/healthz`、`/readyz` 和不存在的静态文件。

开发模式 `npm run dev` 仅绑定 loopback，默认把 `/api` 代理至 `http://127.0.0.1:18999`。与后端使用同一主机名，避免 Host/Origin 与会话校验失败；正式服务的同源模式不需要代理。

认证模式下登录使用 `/auth/login {token}` 换取 HttpOnly 会话；默认回环服务由 `/auth/session` 返回本机 local editor 身份，可直接打开 UI。凭据不写入 Web Storage。CSRF 只保存在页面内存，刷新通过 `/auth/session` 重取。每笔写入绑定读取时的 generation、全局/对象 revision、客户端生成 request_id；超时保留请求编号供回执核对，不自动重试创建。浏览器 sessionStorage 只保存节点坐标和待核对的请求编号，不保存访问凭据、编辑正文或资产事实。

当前 UI 为图首页、全库搜索、实体详情/来源/变更、邻接探索、总览/部署/访问模板、列表、实体与关系 CRUD、主机管理入口子表单、原子关系替换、批量 JSON 操作、预览/冲突/回执。图中的关系是登记事实，不代表实时监听、连通或物理布线。
