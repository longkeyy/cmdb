# CMDB 容器与 Authelia 双登录

从仓库根目录操作。使用单实例和固定的 Compose 项目名。配置、数据和快照分别持久化，勿执行 docker compose down -v。默认发布到回环地址。迁移前先用隔离项目和测试数据演练。

## 初始化

```sh
export COMPOSE_PROJECT_NAME=cmdb
export CMDB_PORT=8765  # 示例，实际选择主机分配范围内的空闲端口
export CMDB_PUBLIC_URL=https://cmdb.example.org
docker compose build
docker compose run --rm cmdb auth init --auth-dir /config
# 空库才执行下一行，迁移已有库时改用后文恢复步骤
docker compose run --rm cmdb init
docker compose up -d
docker compose ps
```

在受控终端通过 docker compose exec cmdb sh 进入容器访问 /config/reader.token 和 /config/editor.token。按角色安全分发，不写进项目配置或日志。两个角色是全库权限，项目接入优先分发只读令牌。替换容器后保持原卷与环境变量，镜像内置从固定版本源码构建的全文检索扩展。

## 反向代理

在宿主机终止 TLS，保留原始 Host、Origin 和 Authorization。整个平台由应用认证，包括登录页面。不得在站点或上级路由继承 Authelia forward-auth、auth_request 或将 401 改写成登录跳转。下例放在已配置证书的独立 Nginx HTTPS server 中，端口与实际发布值一致。

```nginx
location / {
    proxy_pass http://127.0.0.1:8765;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header Authorization $http_authorization;
    proxy_buffering off;
    proxy_read_timeout 300s;
}
```

回调路径的访问日志应省略查询串，避免记录临时授权码。仅向可信网络开放。外部检查 /mcp 时使用 POST，缺少令牌应返回 401 且没有 Location，带合法令牌应能完成 initialize 和 tools/list。检查时禁止自动跟随重定向。

## 可选的 OIDC

在 Authelia 为 CMDB 注册机密客户端，使用 authorization_code、response_type code、client_secret_basic、PKCE S256 和 openid groups。精确注册下方回调，确保授权组可从用户信息获取。Authelia 端保存密钥摘要。下列组名及域名仅为示例。

```sh
docker compose run --rm -T --entrypoint sh cmdb -c 'umask 077; cat > /config/oidc.secret' < /secure/cmdb-client-secret
export CMDB_OIDC_ISSUER=https://auth.example.org
export CMDB_OIDC_CLIENT_ID=cmdb
export CMDB_OIDC_CLIENT_SECRET_FILE=/config/oidc.secret
export CMDB_OIDC_REDIRECT_URL="$CMDB_PUBLIC_URL/api/v1/auth/oidc/callback"
export CMDB_OIDC_READER_GROUP=cmdb-readers
export CMDB_OIDC_EDITOR_GROUP=cmdb-editors
docker compose up -d
```

持久配置时将非敏感变量写入部署环境。浏览器可选择 Authelia 或本地令牌。退出 CMDB 后 Authelia 自身的 SSO 会话可能仍有效。关闭 OIDC 时取消全部 CMDB_OIDC_ 变量并重建容器，保留 CMDB_PUBLIC_URL 和本地认证卷。

## 离线迁移

冻结写入，核对待确认的请求回执，停止源服务。使用源端配套二进制导出到私有新目录。不要直接拷贝活跃库。通过加密通道将目录传至目标机，核对文件校验和。

```sh
# 源端
umask 077
bin/cmdb --standalone --db "$HOME/.cmdb/main.lbdb" export --format jsonl --out ./snapshot
# 目标端，已初始化认证，数据卷中尚无 main.lbdb
docker compose stop cmdb
tar -C ./snapshot -cf - . | docker compose run --rm -T --entrypoint sh cmdb -c 'set -eu; mkdir /backups/import; tar -xf - -C /backups/import'
docker compose run --rm cmdb --standalone restore --from /backups/import --target /data/main.lbdb
docker compose run --rm cmdb --standalone --db /data/main.lbdb doctor
docker compose run --rm cmdb --standalone --db /data/main.lbdb reindex
docker compose up -d
```

对比实体、关系、变更计数和逻辑实例 ID，抽查拓扑、全文查询、双登录和 MCP。恢复会生成新 generation，重新生成草稿。验证通过再切换客户端。首次新写入前可停止目标并重启源服务回退，之后应先冻结目标并核对增量。保留独立加密备份，定期向新库演练恢复。

## 验证范围

2026-12-27 在 Linux ARM64 容器中验证断网初始化、macOS 示例主机快照恢复、doctor、reindex、全文查询以及模拟公开 Host 下的 MCP initialize 和 tools/list。LadybugDB 0.17.0 的 Linux ARM64 在线 INSTALL fts 曾返回 404，镜像从校验过的引擎和扩展源码构建并预置 FTS。OIDC 使用测试提供方。AMD64、实际 Authelia 和生产反代尚待验证。

## MCP 接入（2026-12-28）

在工作台打开「MCP 接入」。交互式 Codex 在项目 .codex/config.toml 中使用以下配置，移除旧的 command、args、env 和 bearer_token_env_var。

```toml
[mcp_servers.cmdb]
url = "https://cmdb.lucene.cc/mcp"
enabled = true
```

运行 `codex mcp login cmdb`，用 Authelia 登录并核对授权页的客户端、本机回调和全库权限。仅批准本人发起的请求。支持原生客户端动态注册、本机高端口 /callback 或 /callback/随机串、授权码与 PKCE S256。访问令牌最长 10 分钟，刷新时轮换，授权最长 1 小时，重启后需重新登录。注册信息与授权均在内存中。若报 Dynamic registration failed: HTTP 405 Method Not Allowed，先用 `codex mcp get cmdb` 检查 URL 是否仍为旧本地端口，再检查 /.well-known/oauth-authorization-server 和 /oauth/register 是否被反代覆盖。不要将 OAuth 路由交给全站 forward-auth。

自动化调用由 Authelia 编辑组管理员在「Token 管理」中按用途创建令牌。默认只读 30 天，名称不构成项目数据隔离。仅显示一次，保存在密钥管理器，通过 CMDB_TOKEN 环境变量注入。为上述 TOML 添加 `bearer_token_env_var = "CMDB_TOKEN"`，无需 OAuth 登录。测试通过后再撤销旧令牌。禁用可恢复，撤销不可逆。专用令牌不能用作 Web 登录或 REST 凭据。原有本地 editor/reader 凭据保持兼容。

认证目录必须允许服务账户写入。/config/mcp-tokens.json 存放令牌摘要和最近 200 条事件，需随认证目录加密备份，不包含在资产快照内。恢复旧认证目录可能重新启用已撤销令牌。升级不修改数据库结构；回退时使用原 Compose 镜像摘要并保留全部挂载，旧版仅识别原本地凭据。

### Codex 授权返回 invalid_request（2026-12-28）

若动态注册成功但 /oauth/authorize 返回 400，检查 resource。部分客户端发送站点根地址 https://cmdb.lucene.cc/。access2 同时接受配置域名的精确根地址和 /mcp，授权范围始终仅限 MCP。授权、换码和刷新共用同一校验。不要将完整授权链接、回调或令牌写进日志。服务重启会清空动态注册，重新运行 codex mcp login cmdb 获取新链接。回退使用 compose.pre-access2.yaml，旧版只支持 /mcp 或省略 resource。

### 允许访问后下载空 consent 文件（2026-12-28）

Chrome 在 Referrer-Policy 为 no-referrer 时会把同源授权表单 POST 的 Origin 设成 null，旧版会以无响应体的 403 拒绝。access3 在同源确认页 GET 使用 same-origin，回调仍为 no-referrer。空来源、null、跨域和无效 CSRF 仍返回 403，并提供文本说明。Chrome 隔离测试从模拟身份完成授权页点击并到达本机回调。实际 Authelia 用户需重新登录确认。回退至 access2 使用 compose.pre-access3.yaml，会重新引入此问题。

### 远程终端设备授权

从仓库根目录执行 `python3 scripts/cmdb-device.py -- codex`，在手机浏览器打开 https://cmdb.lucene.cc/oauth/device ，输入本人终端显示的代码，使用 Authelia 登录，核对设备代码与全库角色后选择允许或拒绝。手机需能访问内网 CMDB。终端自动轮询，代码 5 分钟有效、仅可兑换一次。脚本仅向子进程注入 CMDB_TOKEN，启动 Codex 时自动设置本次 MCP 地址和令牌变量。访问最长 10 分钟，脚本不保存刷新令牌。长期自动化使用专用令牌。

### SSH 终端原生 OAuth

在交互式终端添加 CMDB，已添加的客户端只需运行登录命令。若添加时已进入自动授权，先结束该等待再以 --no-browser 登录。

| 客户端 | 添加服务 | 登录 |
| --- | --- | --- |
| Codex | `codex mcp add cmdb --url https://cmdb.lucene.cc/mcp` | `codex mcp login cmdb --no-browser` |
| Claude Code | `claude mcp add --scope user --transport http cmdb https://cmdb.lucene.cc/mcp` | `claude mcp login cmdb --no-browser` |

在可访问内网的浏览器打开本人终端显示的链接，登录 Authelia 并核对权限。默认「本机授权」自动跳转。选择「远程终端授权」并允许后，复制完整回调地址，在 60 秒内粘贴到原终端的回调提示处。若浏览器限制剪贴板，请手动复制。授权码只可兑换一次，拒绝或超时后重新发起。请勿将链接或回调写入日志、聊天或 shell 命令。
