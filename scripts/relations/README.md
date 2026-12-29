# CMDB：从台账、Outline 与 Compose 提取关系并核对候选库

`scripts/relations/pipeline.py` 在新目录生成 LadybugDB 影子库和差异清单。适用于导入来源返回 `SOURCE_READ_ONLY` 的场景。线上 CMDB 只通过 CLI 分页读取。

## 准备

在仓库根目录执行 `make build`。需要 Python 3.10+ 和 PyYAML 6，另可用 `CMDB_RELATIONS_CLI` 指定本次构建的可执行文件。请用 `--repo` 指定包含 cmdb.md 和 Ansible Inventory 的外部仓库。复制 devops.example.json 为 devops.json，并按实际环境填写规则。规则文件属于可信代码，先审阅再用，尤其是 SSH 主机和目录。仅本地预览可省略所有在线参数。

```sh
umask 077
out="$HOME/.cmdb/relations-$(date +%Y%m%d-%H%M%S)"
python3 scripts/relations/pipeline.py build --out "$out" --materialize
```

以下命令额外读取已映射的 Outline 台账并搜索 RAGFlow，核对两个指定的 SSH 项目，通过认证服务比对现有 ID。每次使用新目录。Outline 读取环境变量 OUTLINE_API_TOKEN 或现有 Outline MCP 环境文件。CMDB 使用本机受控令牌文件，可使用只读角色。SSH 严格检查已登记的主机密钥。

```sh
next="$HOME/.cmdb/relations-next-$(date +%Y%m%d-%H%M%S)"
python3 scripts/relations/pipeline.py build --out "$next" --previous "$out" \
  --document 0a317c88-fb49-4419-a2d2-7c79c4200868 --query RAGFlow --limit 2 \
  --live --server https://cmdb.lucene.cc --token-file "$HOME/.config/cmdb/h15-editor.token" \
  --materialize
```

- 去掉 `--materialize` 只生成计划和差异。查看 summary.md、review.json、migration/coverage.json。提供 --server 才输出线上差异，--materialize 落库后生成 doctor.json。目录中含内部路径、资产标识及关系，禁止上传计划、缓存和数据库。
- `--document`、`--query` 均可重复，优先文档 ID。只处理本轮选中的文档。最多取 100 页，正文仅在内存中处理。增量缓存匹配同一规则、来源和正文哈希，重新抓取后只复用匹配结果，每次重建完整候选图。只使用受信的本机上轮目录。未映射的文档进入待核对项。未配置定时执行。
- 语义映射由助手或维护者在核对原文后写入 devops.json 的 reviewed_facts。以唯一服务标题、证据行原文的 UTF-8 SHA-256（不含换行）、资源名、关系方向和类型定位。变更后要求重新核对。writer 对应明确记录的写入组件。仅同机证据明确时使用 co_located。助手不需要向其他模型上传台账。表格、端口和 Caddy 沿用 Go 迁移器。
- 只把明确的服务依赖及所选 Compose 主服务的必需 depends_on 纳入依赖图。Compose 指定的是启动依赖，容器运行也不能证明业务健康。未核验的方向、可选组件、停止记录不作故障结论。运行观察与配置匹配分别报告。端口和凭据不做变更。

## 查询和回退

以下命令依次运行，避免同时占用同一数据库。MCP 以 stdio 启动，可在客户端独立注册为 cmdb-candidate。反向查询输入实际资产 ID，仅遍历 runs_on、depends_on 和 uses。

```sh
cli="${CMDB_RELATIONS_CLI:-bin/cmdb}"
"$cli" --standalone --db "$next/candidate.lbdb" --read-only search Outline
python3 scripts/relations/pipeline.py impact "$next/migration/plan.json" host:devops:192-168-3-15
"$cli" --standalone --db "$next/candidate.lbdb" --read-only mcp
```

测试使用 `python3 -m unittest discover -s scripts/relations` 和 `sh scripts/go.sh test ./...`。候选库可直接停用。切换线上需遵循 [远程部署说明](../../REMOTE.md)，先冻结写入，复核实例、代次、修订号和全量差异，离线备份并保留原库历史。新实例会改变实例标识并重建迁移历史。发生新写入后先核对增量。

2026-12-28 已在 macOS ARM64 验证新库、只读 SSH、Outline MCP、在线只读差异和离线查询。3.18 使用仓库 Compose 核对，未实机验证。未执行生产切换。
