# CMDB

本地优先的资产与关系台账：Go + 内嵌 LadybugDB、Ant Design/Cytoscape 界面、REST API、HTTP/stdio MCP 共用一个内核。CMDB 的记录和关系图表示登记事实，不能证明网络连通、当前运行状态或故障影响传播。

## 快速安装

安装脚本默认下载 [最新正式版](https://github.com/longkeyy/cmdb/releases/latest)，自动选择系统和处理器，校验 SHA-256 后安装到当前用户目录。无需 sudo、Go、Node.js 或 Python。发布包包含 LadybugDB 动态库和全文搜索扩展 FTS。

### Linux 和 macOS

```bash
curl -fsSL https://raw.githubusercontent.com/longkeyy/cmdb/main/install.sh | bash
```

程序安装到 `~/.local/lib/cmdb/` 的版本目录，命令入口为 `~/.local/bin/cmdb`。如果该目录尚未加入 PATH，脚本会在 Bash 的 `~/.bashrc` 或 Zsh 的 `.zshrc` 中追加一行。重新打开终端，或在当前终端执行：

```bash
export PATH="$HOME/.local/bin:$PATH"
cmdb --help
```

想先检查脚本再执行，或自选版本，可以下载后运行。将 `X.Y.Z` 替换为发布页上的版本号。设置 `CMDB_NO_MODIFY_PATH=1` 可以自行管理 PATH。

```bash
curl -fsSLO https://raw.githubusercontent.com/longkeyy/cmdb/main/install.sh
less install.sh
CMDB_VERSION=X.Y.Z bash install.sh
```

### Windows x64

安装 Microsoft Visual C++ 2015–2022 x64 运行库，在 PowerShell 中执行：

```powershell
irm https://raw.githubusercontent.com/longkeyy/cmdb/main/install.ps1 | iex
```

程序安装到 `%LOCALAPPDATA%\Programs\cmdb`，自动添加到用户 PATH。指定版本时可先下载 [install.ps1](https://raw.githubusercontent.com/longkeyy/cmdb/main/install.ps1)，再执行 `.\install.ps1 -Version X.Y.Z`。

### 首次启动

```sh
cmdb init
cmdb serve --host 127.0.0.1 --port 18889
```

浏览器打开 <http://127.0.0.1:18889>。默认数据库位于 `~/.cmdb/main.lbdb`。升级前先备份数据，停止服务，重新运行快速安装命令，再启动服务。安装脚本只更新程序文件。Windows 升级后会输出旧版本备份路径。

## 手动安装

从 [最新正式版](https://github.com/longkeyy/cmdb/releases/latest) 或 [历史版本](https://github.com/longkeyy/cmdb/releases) 下载 `SHA256SUMS` 和同一版本的安装包。按文件名后缀选择平台。

| 系统 | x86_64 / Intel | ARM64 / Apple Silicon |
| --- | --- | --- |
| Linux | `_linux_amd64.tar.gz` | `_linux_arm64.tar.gz` |
| macOS | `_darwin_amd64.tar.gz` | `_darwin_arm64.tar.gz` |
| Windows | `_windows_amd64.zip` | — |

Linux / macOS 可将 `install.sh` 和下载文件放在同一目录，运行 `CMDB_DOWNLOAD_DIR="$PWD" bash install.sh` 离线安装。完全手动安装时，在只含本次下载文件的目录中执行：

```bash
(
  set -eu
  set -- cmdb_*.tar.gz
  [ "$#" -eq 1 ] && [ -f "$1" ] || exit 1
  expected=$(awk -v name="$1" '$2 == name {print $1}' SHA256SUMS)
  if command -v sha256sum >/dev/null; then
    actual=$(sha256sum < "$1")
  else
    actual=$(shasum -a 256 < "$1")
  fi
  [ "${actual%% *}" = "$expected" ] || exit 1
  dest="$HOME/.local/lib/cmdb/${1%.tar.gz}"
  mkdir -p "$HOME/.local/bin" "$HOME/.local/lib/cmdb"
  mkdir "$dest"
  tar -xzf "$1" -C "$dest"
  "$dest/cmdb" --help
  ln -s "$dest/cmdb" "$HOME/.local/bin/cmdb"
)
```

Windows 在下载目录打开 PowerShell，执行以下命令校验并解压：

```powershell
$files = @(Get-ChildItem cmdb_*_windows_amd64.zip)
if ($files.Count -ne 1) { throw '请选择一个安装包' }
$archive = $files[0]
$pattern = '^([0-9a-f]{64})\s+' + [regex]::Escape($archive.Name) + '$'
$entry = @(Get-Content .\SHA256SUMS | Where-Object { $_ -match $pattern })
if ($entry.Count -ne 1 -or (Get-FileHash $archive.FullName).Hash -ne $entry[0].Substring(0,64)) { throw '校验失败' }
$dest = Join-Path $env:LOCALAPPDATA "Programs\$($archive.BaseName)"
Expand-Archive -LiteralPath $archive.FullName -DestinationPath $dest -ErrorAction Stop
$env:Path = "$dest;$env:Path"
cmdb --help
```

手动安装后将 Unix 的 `~/.local/bin` 或 Windows 的 `$dest` 加入用户 PATH。移动程序时保留解压后的完整目录。

## 从源码构建

选择与目标系统和 CPU 架构一致的主机。五个平台均需 Go 1.26、Python 3、Node.js 22、npm、Make、CMake、Ninja、curl 和支持 C++20 的编译器。首次构建需联网下载 Go 模块、前端依赖和原生库。

- Linux amd64 / arm64 安装 GCC、G++ 和系统开发头文件。
- macOS amd64 / arm64 运行 `xcode-select --install` 安装 Command Line Tools。
- Windows amd64 先加载 Visual Studio 2022 x64 开发环境以编译 FTS，再使用 **MSYS2 UCRT64** 终端并保留 MSVC 环境变量。可执行 `pacman -S --needed bash make mingw-w64-ucrt-x86_64-python mingw-w64-ucrt-x86_64-gcc`，并确保 `python3`、`node`、`npm`、`go` 和 `gcc` 在该终端可用。

通过 `git clone https://github.com/longkeyy/cmdb.git` 获取源码，进入 `cmdb` 目录。0.0.1 原始标签早于跨平台支持，复现发布包请使用该版本发布说明中注明的构建提交。

在源码根目录运行以下命令，Windows 使用 UCRT64 Bash，并将启动命令中的 `bin/cmdb` 换为 `bin/cmdb.exe`。

```sh
make build
make fts
bin/cmdb init
bin/cmdb serve --host 127.0.0.1 --port 18889
```

构建本机可分发压缩包时，在完成前端构建后运行 `bash scripts/package.sh X.Y.Z`，产物位于 `dist/`。发布新的 `X.Y.Z` 格式 GitHub Release 后，Actions 自动构建五个平台的压缩包并上传 SHA256SUMS。

## 访问与认证

启动后在浏览器打开 <http://127.0.0.1:18889>。

本地 CMDB MCP 端点为 `http://127.0.0.1:18889/mcp`。本机免认证模式允许本机进程以 editor 身份访问，请仅在可信环境使用。绑定非回环地址或显式指定 `--auth-dir` 时需要 token。跨主机使用时请通过加密通道保护凭据。

下文带 `--token-file` 的 CLI 示例使用独立的认证配置。先停止占用同一数据库的服务，再执行以下命令。若凭据已存在，跳过 `auth init`。

```sh
cmdb auth init --auth-dir "$HOME/.config/cmdb"
cmdb serve --auth-dir "$HOME/.config/cmdb" --host 127.0.0.1 --port 8765
```

认证模式下用私有目录中的 `editor.token` 或 `reader.token` 登录。初始化只输出文件路径，token 文件权限为 0600。不要将 token、数据库、迁移计划和快照提交到 Git。`auth rotate --role editor|reader` 使该角色旧 token 与已有会话失效。

LadybugDB C 库及 Go binding 固定为 0.17.0，MCP Go SDK 固定为 1.7.0。`setup-native.py` 校验官方原生归档 SHA-256，再使用 `system_ladybug` 编译；库在 `.cache/native`，二进制在 `bin/cmdb`，界面通过 `go:embed` 嵌入。运行时不需要 Node 或 CDN。源码构建时请保留原生库目录及已安装扩展，移动源码目录后请重新构建。

`--db PATH` 仍可覆盖默认库；`CMDB_DATABASE` 的优先级高于默认路径。默认库目录会按 0700 创建，数据库和锁文件按私有权限保存。

## 日常 CLI 与 MCP

`--read-only` 阻止业务写入和 `init`、`auth init`、`auth rotate`、`migrate apply`、`restore`、`reindex`。`migrate plan` 和 `export` 仍可将结果写入指定的输出目录。

在另一个终端中访问上面启动的认证服务。

```sh
cmdb --server http://127.0.0.1:8765 --token-file "$HOME/.config/cmdb/editor.token" schema
cmdb --server http://127.0.0.1:8765 --token-file "$HOME/.config/cmdb/editor.token" host inspect --address 192.168.3.16 --scope lan
cmdb --server http://127.0.0.1:8765 --token-file "$HOME/.config/cmdb/editor.token" search Outline
cmdb --server http://127.0.0.1:8765 --token-file "$HOME/.config/cmdb/editor.token" topology --view overview
```

`schema` 和 `help recipes` 包含字段、关系规则及任务示例。写入必须携带当前 `expected_generation`、调用者生成并保存的 `request_id`；修改/退役已有对象还需 `if_revision`。先 `apply --dry-run --file changes.json` 检查，再以同一意图执行 `apply --file changes.json`。遇到响应未知时，查原 `request_id` 的回执，或用原意图重放；不能换 key 猜测重试。`--standalone --db PATH` 显式直接访问离线库；服务连接失败时不会自动回退。

登记服务器及 SSH 入口的 JSON 示例：

```json
{
  "expected_generation": "从 schema.meta.generation 读取",
  "request_id": "由调用者生成的唯一请求标识",
  "host": {
    "id": "host:example",
    "name": "示例服务器",
    "addresses": ["192.0.2.10"],
    "scope": "demo"
  },
  "management_entries": [
    {"key": "ssh", "name": "SSH", "address": "192.0.2.10", "protocol": "ssh", "port": 22}
  ]
}
```

将其传给 `host register --file host.json`，可加 `--dry-run`。主机、管理服务、端口实体及三条关联在同一事务登记。

`serve` 同时提供 `/api/v1` 和 `/mcp`（Streamable HTTP）。认证模式下 HTTP MCP 使用 Bearer token；默认回环模式由本机 editor 身份访问。stdio 配置示例：

```json
{
  "mcpServers": {
    "cmdb": {
      "command": "cmdb",
      "args": ["--server", "http://127.0.0.1:8765", "--token-file", "/private/path/editor.token", "mcp"]
    }
  }
}
```

离线 stdio 使用 `--standalone --db /absolute/path/main.lbdb mcp`。两种 stdio 模式均只把 MCP 消息写入 stdout。21 项工具包含完整实体/关系 CRUD、列表/全文搜索、图、事务预览/提交、回执，以及 `inspect_host`、`register_host`、`inspect_service`、`move_service`、`get_topology`。工具描述说明何时调用、必要前置条件和截断/核验限制。维护、任意文件路径、原始 Cypher 和来源切换不开放给 MCP。

每个数据库只允许一个 owner 进程；服务、CLI、stdio、备份共用规范化路径锁。使用服务中的库时应走 HTTP/stdio 桥接，离线维护先停服务。

## Markdown 迁移：先建影子库

```sh
cmdb --standalone migrate plan --markdown /path/to/devops/cmdb.md \
  --inventory /path/to/devops/ansible/inventories/production/hosts.yml \
  --target ./local/candidate.lbdb --out ./local/migration
cmdb --standalone migrate apply --plan ./local/migration/plan.json --target ./local/candidate.lbdb
cmdb --standalone --db ./local/candidate.lbdb doctor
```

多来源用 `--sources sources.json` 替代两个来源简写：

```json
{
  "sources": [
    {"source_id": "devops", "kind": "markdown", "project": "devops", "path": "/path/to/devops/cmdb.md"},
    {"source_id": "inventory", "kind": "inventory", "project": "devops", "path": "/path/to/devops/ansible/inventories/production/hosts.yml"}
  ]
}
```

路径相对 manifest 文件。可提供 `hash` 固定预期来源。计划固定规范化目标、所有来源哈希、版本、候选内容及计划哈希；只支持新目标。`apply` 在取得目标锁后再次检查来源。重复应用同一计划只在候选仍处于原提交 revision 时返回 `already_applied`。

解析 Markdown AST 的已知表列、明确的部署标题、Compose 已发布端口及明确 Caddy 回源条目。未知正文保留为文档引用；敏感表、账号私人字段、业务样本和命令正文不会复制到证据、搜索或审计。每个章节在 `coverage.json` 标记结构化、引用、历史/状态或敏感省略；**引用覆盖不等于全部内容已结构化**。所有登记均带源文件/标题/行号/哈希，默认是文档记录，不推断为实时验证。

Ansible 仅作交叉核对，不把依赖清单自动变成资产。别名/备用 IP/`dependency_only` 差异进入冲突清单。明确确认同机时，在 `host_aliases` 把地址映射到同一稳定 host ID，会合并地址和证据；可用 `entities`/`relations` 补充或修正已审核的结构化映射。`reviews` 记录可解释的差异处理，例如 `prefer_ledger` 或 `keep_distinct_unverified`（保留两个 `conflicted` 身份，等待实机核对），不能把未知身份假装成已验证合并。`h15` 等路由别名也必须在 `host_aliases` 显式指定。

导入来源在 `source_registry` 中保持 `shadow`，其资产和相关关系禁止普通 CRUD。原 Markdown 台账继续权威；本版本没有实现来源切换命令，切换仍须单独验收。

## 离线快照与恢复

```sh
# 先停止 serve / standalone MCP
cmdb --standalone --db ./local/main.lbdb export --format jsonl --out ./local/snapshot
cmdb --standalone restore --from ./local/snapshot --target ./local/restored.lbdb
cmdb --standalone --db ./local/restored.lbdb doctor
cmdb --standalone --db ./local/restored.lbdb reindex
```

快照包含 Entity、Link、Meta、Change、计数、引擎版本和文件/内容校验和，写入私有新目录。恢复只接受新目标，保留逻辑 instance、生成新 generation，旧草稿不能在恢复库执行。活动数据库不能直接复制。全文索引为派生数据：数据事务先标记 dirty，提交后持锁重建；失败会明确返回 `committed=true` 和 `INDEX_NOT_READY`，可用 get/list 核对数据，再离线 reindex，不能当作事务回滚重试。

## 实现边界

图首页是有界总览，分组与聚合路径带投影引用；搜索始终在全库执行。点击实体取一跳，展开、置中、回退不会强制加载全图。分页与投影绑定 instance/generation/revision，发生变更需刷新。大库的全量索引重建和内存记录镜像仍需按实际规模测量；当前没有多用户协作编辑、自动发现、实时探测和已验证的影响分析。

远程部署与 MCP 接入见 [REMOTE.md](REMOTE.md)。
