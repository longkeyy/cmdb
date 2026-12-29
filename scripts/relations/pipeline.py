"""Build a private shadow candidate from reviewed sources, never write a live server."""

import argparse
from collections import Counter, defaultdict
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import subprocess
import sys

from extract import Graph, attach_page, digest
from outline import iter_documents

HERE = Path(__file__).resolve().parent
CLI = Path(os.environ.get("CMDB_RELATIONS_CLI", HERE.parents[1] / "bin/cmdb"))


def save(path, data):
    with path.open("x", encoding="utf8") as out:
        json.dump(data, out, ensure_ascii=False, indent=2)
        out.write("\n")


def read(path):
    return json.loads(path.read_bytes())


def cmdb(*args):
    result = subprocess.run([CLI, *args], capture_output=True)
    try:
        response = json.loads(result.stdout)
    except ValueError:
        raise RuntimeError("CMDB command failed without a JSON response") from None
    if not response["ok"] or result.returncode:
        raise RuntimeError("CMDB: " + response.get("error", {}).get("code", "failed"))
    return response


def source(path, uid, kind="evidence"):
    return dict(
        path=str(path.resolve(strict=True)),
        source_id=uid,
        kind=kind,
        project="devops",
        hash=digest(path.read_bytes()),
    )


def preview(out, stage, sources, db):
    file = out / (stage + ".json")
    save(file, sources)
    cmdb(
        "--standalone",
        "migrate",
        "plan",
        "--sources",
        file,
        "--target",
        db,
        "--out",
        out / stage,
    )
    plan = read(out / stage / "plan.json")
    if plan["conflicts"]:
        raise ValueError(
            "Unresolved conflicts, see " + str(out / stage / "coverage.json")
        )
    return plan


def fetch(server, token):
    snap = {}
    version = None
    for kind, plural in [("entity", "entities"), ("relation", "relations")]:
        args = []
        snap[plural] = []
        while True:
            response = cmdb(
                "--read-only",
                "--server",
                server,
                "--token-file",
                token,
                kind,
                "list",
                "--include-deprecated",
                "--limit",
                "200",
                *args,
            )
            meta = {
                k: response["meta"][k]
                for k in ("instance_id", "generation", "db_revision")
            }
            if version and meta != version:
                raise RuntimeError("CMDB changed during read")
            version = meta
            data = response["data"]
            snap[plural].extend(data["items"])
            if not data["has_more"]:
                break
            args = ["--cursor", data["next_cursor"]]
    snap["version"] = version
    return snap


def document_ids(old, base):
    # Match only unique headings inside this source. Avoid reusing line IDs for new topics.
    def sections(snapshot):
        found = {}
        for e in snapshot["entities"]:
            if (
                e["kind"] != "document"
                or e["source_id"] != "devops"
                or ":derived:" in e["id"]
            ):
                continue
            if e["name"] in found:
                raise ValueError("Ambiguous document heading")
            found[e["name"]] = e["id"]
        return found

    previous = sections(old)
    return {
        raw: previous.get(name, "document:devops:topic:" + digest(name.encode())[:24])
        for name, raw in sections(base).items()
    }


def diff(old, new):
    report = dict(version=old.get("version"))
    for group in ("entities", "relations"):
        a, b = ({r["id"]: r for r in x[group]} for x in (old, new))

        def fields(r):
            return {
                k: v
                for k, v in r.items()
                if k not in {"created_at", "updated_at", "revision", "evidence"}
            }

        report[group] = dict(
            added=sorted(b.keys() - a.keys()),
            removed=sorted(a.keys() - b.keys()),
            changed=sorted(
                k for k in a.keys() & b.keys() if fields(a[k]) != fields(b[k])
            ),
            native=sorted(k for k in a if a[k].get("source_id") == "native"),
        )

    def docs(snap):
        items = defaultdict(list)
        for x in snap["entities"]:
            if x["kind"] == "document":
                items[(x["source_id"], x["name"])].append(x["id"])
        return items

    before, after = docs(old), docs(new)
    report["moved_sections"] = {
        v[0]: after[k][0]
        for k, v in before.items()
        if len(v) == 1 and len(after.get(k, [])) == 1 and v != after[k]
    }
    return report


def impact(snapshot, uid):
    nodes = {x["id"]: x for x in snapshot["entities"]}
    if uid not in nodes:
        raise ValueError("Unknown entity ID")
    incoming = defaultdict(list)
    for e in snapshot["relations"]:
        if e["kind"] in ("depends_on", "uses", "runs_on") and e["status"] == "active":
            incoming[e["to_id"]].append(e)
    seen = {uid}
    queue = [uid]
    result = []
    for current in queue:
        for edge in incoming[current]:
            prev = edge["from_id"]
            if prev in seen or nodes[prev]["status"] in ("stopped", "deprecated"):
                continue
            seen.add(prev)
            queue.append(prev)
            result.append(
                {
                    "id": prev,
                    "name": nodes[prev]["name"],
                    "via": edge["kind"],
                    "target": current,
                }
            )
    return result


def summary(report, candidate):
    names = {r["id"]: r["name"] for r in candidate["entities"]}

    def clean(name):
        # Plain table cells, including for names from the ledger.
        return (
            name.replace("|", "／")
            .replace("\n", " ")
            .replace("<", "＜")
            .replace(">", "＞")
            .replace("[", "［")
            .replace("]", "］")
        )

    lines = [
        "# CMDB 候选库关系核对",
        "",
        f"采集时间 {report['at']}。共 {len(names)} 个实体、{len(candidate['relations'])} 条关系。仅供核对，关系按文档登记。",
        "",
    ]
    if change := report.get("comparison"):
        lines.extend(["| 类型 | 新增 | 字段变化 | 缺失 |", "|---|---:|---:|---:|"])
        for group in ("entities", "relations"):
            lines.append(
                "| "
                + group
                + " | "
                + " | ".join(
                    str(len(change[group][k])) for k in ("added", "changed", "removed")
                )
                + " |"
            )
    rows = []
    for link in candidate["relations"]:
        if link["kind"] not in ("depends_on", "uses", "feeds_into"):
            continue
        refs = []
        for ev in link["evidence"]:
            if "uri" in ev:
                refs.append(f"Outline L{ev['line_start']}")
            elif "field" in ev:
                refs.append(ev["field"])
            else:
                refs.append(f"cmdb.md L{ev['line_start']}")
        rows.append(
            "| "
            + " | ".join(
                map(
                    clean,
                    [
                        names[link["from_id"]],
                        link["kind"],
                        names[link["to_id"]],
                        "、".join(refs),
                    ],
                )
            )
            + " |"
        )
    lines.extend(
        [
            "",
            "## 服务依赖、资源使用与数据流",
            "",
            "| 来源 | 关系 | 目标 | 证据 |",
            "|---|---|---|---|",
            *sorted(rows),
        ]
    )
    if report["observations"]:
        lines.extend(
            [
                "",
                "## Compose 只读核对",
                "",
                "| 服务 | 配置依赖匹配 | 目标容器均在运行 |",
                "|---|---|---|",
            ]
        )
        for row in report["observations"]:
            lines.append(
                f"| {clean(names[row['app']])} | {row['config_matched']} | {row['running_matched']} |"
            )
    lines.extend(
        [
            "",
            "## 核对边界",
            "",
            "运行状态仅覆盖上表列出的项目。数据流不参与反向影响推断。详细差异见同目录 review.json。",
            "",
        ]
    )
    for issue in report["pending"]:
        lines.append(
            "- "
            + clean(
                issue["reason"]
                + " "
                + issue.get("app", "")
                + " "
                + ", ".join(issue.get("names", []))
            )
        )
    return "\n".join(lines) + "\n"


def build(args):
    os.umask(0o077)
    out = args.out.resolve()
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    stamp = datetime.now(timezone.utc).isoformat()
    repo = args.repo.resolve()
    mapping = source(args.rules, "mapping")
    cfg = read(args.rules)
    sources = [
        source(repo / "cmdb.md", "devops", "markdown"),
        source(
            repo / "ansible/inventories/production/hosts.yml",
            "devops-inventory",
            "inventory",
        ),
        mapping,
    ]
    for i, item in enumerate(cfg["compose"]):
        sources.append(source(repo / item["file"], f"compose-{i}"))
    manifest = dict(sources=sources, reviews=cfg["reviews"])
    db = out / "candidate.lbdb"
    base = preview(out, "baseline", manifest, db)
    graph = Graph(base)
    graph.ledger(
        base["coverage"],
        (repo / "cmdb.md").read_text().splitlines(),
        cfg.get("reviewed_facts", []),
    )
    for item, src in zip(cfg["compose"], sources[3:], strict=True):
        graph.compose(item, src)
        if item.get("optional"):
            graph.pending.append(
                dict(
                    reason="optional dependencies excluded",
                    app=item["name"],
                    names=item["optional"],
                )
            )
    observations = (
        [graph.observe(item, stamp) for item in cfg["observations"]]
        if args.live
        else []
    )
    cache = read(args.previous / "matches.json") if args.previous else {}
    signature = digest(
        json.dumps(sources).encode() + (HERE / "extract.py").read_bytes()
    )
    pages = []
    for doc in iter_documents(args.query, args.document, args.limit):
        pages.append(
            attach_page(
                graph, doc, cfg["outline"].get(doc["id"]), cache, signature, stamp
            )
        )
    save(out / "matches.json", cache)
    save(out / "observations.json", dict(at=stamp, pages=pages, compose=observations))
    sources.append(source(out / "observations.json", "observations"))
    prior = fetch(args.server, args.token_file) if args.server else {"entities": []}
    manifest.update(
        document_ids=document_ids(prior, base["candidate"]),
        entities=list(graph.new.values()),
        relations=list(graph.links.values()),
    )
    final = preview(out, "migration", manifest, db)
    candidate = final["candidate"]
    report = dict(
        at=stamp,
        entities=Counter(x["kind"] for x in candidate["entities"]),
        relations=Counter(x["kind"] for x in candidate["relations"]),
        enriched=Counter(x["kind"] for x in graph.links.values()),
        reviews=cfg["reviews"],
        pending=graph.pending,
        pages=pages,
        observations=observations,
    )
    if args.server:
        report["comparison"] = diff(prior, candidate)
    save(out / "review.json", report)
    (out / "summary.md").write_text(summary(report, candidate), encoding="utf-8")
    if args.materialize:
        cmdb(
            "--standalone",
            "migrate",
            "apply",
            "--plan",
            out / "migration/plan.json",
            "--target",
            db,
        )
        doctor = cmdb("--standalone", "--read-only", "--db", db, "doctor")["data"]
        if (doctor["entity_count"], doctor["relation_count"]) != (
            len(candidate["entities"]),
            len(candidate["relations"]),
        ):
            raise RuntimeError("Candidate count mismatch")
        save(out / "doctor.json", doctor)
    print(
        json.dumps(
            {
                k: report[k]
                for k in ["entities", "relations", "enriched", "pending", "pages"]
            },
            ensure_ascii=False,
        )
    )


def main():
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(required=True)
    cmd = sub.add_parser("build")
    cmd.set_defaults(run=build)
    cmd.add_argument("--repo", type=Path, default=HERE.parents[1])
    cmd.add_argument("--rules", type=Path, default=HERE / "devops.json")
    cmd.add_argument("--out", type=Path, required=True)
    cmd.add_argument("--previous", type=Path)
    cmd.add_argument("--document", action="append", default=[])
    cmd.add_argument("--query", action="append", default=[])
    cmd.add_argument("--limit", type=int, default=10)
    cmd.add_argument("--server")
    cmd.add_argument("--token-file", type=Path)
    cmd.add_argument("--live", action="store_true")
    cmd.add_argument("--materialize", action="store_true")
    cmd = sub.add_parser("impact")
    cmd.add_argument("plan", type=Path)
    cmd.add_argument("id")
    cmd.set_defaults(
        run=lambda a: print(
            json.dumps(
                impact(read(a.plan)["candidate"], a.id), ensure_ascii=False, indent=2
            )
        )
    )
    args = p.parse_args()
    if bool(getattr(args, "server", None)) != bool(getattr(args, "token_file", None)):
        p.error("Provide both --server and --token-file")
    args.run(args)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, ValueError, OSError) as err:
        sys.exit(str(err))
