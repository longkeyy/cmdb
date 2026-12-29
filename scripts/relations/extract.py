"""Enrich a DevOps migration preview. All new facts remain documented."""

from collections import defaultdict
from hashlib import sha256
import json
import re

import verify

TYPES = {
    "PostgreSQL": "database",
    "Redis": "cache",
    "Valkey": "cache",
    "RustFS": "storage",
    "Elasticsearch": "database",
    "MySQL": "database",
    "MinIO": "storage",
    "Kvrocks": "cache",
    "NATS": "queue",
}
SKIP = re.compile(
    r"密码|凭据|令牌|口令|账号|secret|token|passwd|password|dsn|api[-_ ]?key|://|备份|回滚|示例|历史|停用|停机|移除|停止|已删除|不再|计划|可选|未启用|已退出|原有",
    re.I,
)
STOP = re.compile(r"当前状态.*docker compose stop|当前状态.*已停止|已停用|暂时停机")
AUTH = re.compile(r"^Authelia \(([0-9.]+)\)$")
COMPONENT = re.compile(
    r"^[-*] (Postgres(?:QL)?|Redis|MySQL)[：:]\s*`([a-z][a-z0-9_-]{1,62})`(?:[，,]镜像\s*`[^\s`]+`(?:，数据目录\s*`/[\w./-]+`)?)?\s*$"
)
STORAGE = re.compile(
    r"^[-*] (附件数据|存储)[：:]\s*`(/(?:opt|data)/[a-zA-Z0-9_./-]+)`(?:；.*)?$"
)
CLOUD = re.compile(
    r"^已将 `(E[A-Z0-9]{10,16})` / `([a-z0-9]+\.cloudfront\.net)` 源站从 [\w.-]+ 改为 `([a-z0-9.-]+\.[a-z]+)`，HTTPS-only"
)


def digest(data):
    return sha256(data).hexdigest()


def safe_lines(lines, first=1):
    fence = None
    for n, line in enumerate(lines, first):
        mark = re.match(r"^\s*(`{3,}|~{3,})", line)
        if mark:
            if not fence:
                fence = mark[1]
            elif line.strip().startswith(fence) and not line.strip().strip(fence[0]):
                fence = None
            continue
        if not fence and (line.startswith("#") or not SKIP.search(line)):
            yield n, line


def ref(source, title, n):
    return dict(
        source_id=source["source_id"],
        path=source["path"],
        file_sha256=source["hash"],
        heading=title,
        line_start=n,
        line_end=n,
    )


class Graph:
    def __init__(self, plan):
        base = plan["candidate"]
        self.nodes = {x["id"]: x for x in base["entities"]}
        self.edges = {
            (x["from_id"], x["kind"], x["to_id"], x.get("qualifier", "")): x
            for x in base["relations"]
        }
        self.new = {}
        self.links = {}
        self.pending = []
        self.components = defaultdict(dict)
        self.services = {}
        self.placements = {}
        self.docs = {}
        self.hosts = {
            a: e["id"]
            for e in self.nodes.values()
            if e["kind"] == "host"
            for a in e["addresses"]
        }
        self.source = plan["sources"][0]

    def add(self, kind, name, key, ev, **attrs):
        uid = f"{kind}:devops:derived:" + digest(key.encode())[:20]
        if uid in self.nodes:
            raise ValueError("Derived ID collides with baseline")
        record = dict(
            id=uid,
            name=name,
            kind=kind,
            source_id="devops",
            project="devops",
            status="unknown",
            verification="documented",
            attributes=attrs,
            evidence=[ev],
        )
        old = self.new.setdefault(uid, record)
        if old != record:
            raise ValueError("Conflicting derived identities")
        return uid

    def link(self, a, kind, b, *refs):
        key = (a, kind, b, "")
        if key in self.edges:
            return
        edge = self.links.setdefault(
            key,
            dict(
                from_id=a,
                kind=kind,
                to_id=b,
                source_id="devops",
                status="active",
                verification="documented",
                evidence=[],
            ),
        )
        for ev in refs:
            if ev not in edge["evidence"]:
                edge["evidence"].append(ev)
        return edge

    def resource(
        self,
        app,
        name,
        typ,
        ev,
        relation="depends_on",
        config=None,
        local=False,
        **attrs,
    ):
        uid = self.add(
            "resource", name, app + ":" + name, ev, resource_type=typ, **attrs
        )
        if config:
            self.new[uid]["evidence"].append(config)
        self.link(uid, "documented_by", self.docs[app], ev)
        if local or config:
            self.link(
                uid, "runs_on", self.placements[app], ev, *([config] if config else [])
            )
        link = self.link(app, relation, uid, ev, *([config] if config else []))
        self.components[app][name] = link
        return uid

    def ledger(self, sections, lines, facts=()):
        work = []
        for row in sections:
            if row.get("source_id") != "devops" or row["category"] not in (
                "structured",
                "reference_only",
            ):
                continue
            title, start = row["heading"], row["line_start"]
            doc = f"document:devops:section:{start}"
            content = lines[start : row["line_end"]]
            if SKIP.search(title) or any(STOP.search(line) for line in content):
                continue
            ev = ref(self.source, title, start)
            if auth := AUTH.fullmatch(title):
                host = self.hosts.get(auth[1])
                if not host:
                    continue
                app = self.add("service", "Authelia", title, ev)
                self.link(app, "runs_on", host, ev)
                self.link(app, "documented_by", doc, ev)
            else:
                service = [
                    i for i in row["entity_ids"] if self.nodes[i]["kind"] == "service"
                ]
                if len(service) != 1:
                    if title.startswith("CloudFront："):
                        self.cloud(doc, title, content, start + 1)
                    continue
                app = service[0]
                (host,) = [
                    b for a, k, b, _ in self.edges if a == app and k == "runs_on"
                ]
            if title in self.services:
                raise ValueError("Ambiguous service heading")
            self.services[title] = app
            self.docs[app] = doc
            self.placements[app] = host
            work.append((app, title, content, start + 1))
        # Semantic review is pinned to a single line within a single service.
        for fact in facts:
            section = fact["section"]
            matches = [
                (app, n)
                for app, title, content, first in work
                if title == section
                for n, text in enumerate(content, first)
                if digest(text.encode()) == fact["line_sha256"]
            ]
            if len(matches) != 1:
                self.pending.append(
                    dict(reason="reviewed evidence changed", section=section)
                )
                continue
            app, n = matches[0]
            if fact["kind"] not in {"depends_on", "uses", "feeds_into"}:
                raise ValueError("Unsupported reviewed relationship")
            resource = self.resource(
                app,
                fact["name"],
                fact["type"],
                ref(self.source, section, n),
                fact["kind"],
                local=fact.get("co_located") is True,
            )
            if writer := fact.get("writer"):
                ev = ref(self.source, section, n)
                child = self.add(
                    "service",
                    self.nodes[app]["name"] + " / " + writer,
                    app + ":" + writer,
                    ev,
                )
                self.link(child, "documented_by", self.docs[app], ev)
                self.link(child, "feeds_into", resource, ev)
        for app, title, content, first in work:
            for n, line in safe_lines(content, first):
                ev = ref(self.source, title, n)
                if m := COMPONENT.fullmatch(line):
                    name = m[2]
                    if not re.search(
                        r"(?:^|[-_])(?:postgres(?:ql)?|redis|mysql|db)$", name
                    ):
                        continue
                    self.resource(
                        app,
                        name,
                        "cache" if m[1] == "Redis" else "database",
                        ev,
                        local="数据目录" in line,
                    )
                elif (
                    (m := STORAGE.fullmatch(line))
                    and ".." not in m[2]
                    and not re.search("config|secret|auth|/\\.", m[2], re.I)
                ):
                    self.resource(
                        app, m[2], "storage", ev, "uses", path=m[2], local=True
                    )
                elif title.startswith("Authelia (") and (
                    m := re.fullmatch(
                        r"[-*] 宿主机监听：`127\.0\.0\.1:([0-9]{2,5})`", line
                    )
                ):
                    matches = [
                        a
                        for a, k, b, _ in self.edges
                        if k == "bound_to"
                        and b == self.placements[app]
                        and self.nodes[a].get("addresses") == ["127.0.0.1"]
                        and self.nodes[a].get("port") == int(m[1])
                    ]
                    if len(matches) == 1:
                        self.link(app, "exposes", matches[0], ev)
            # Callback URLs are deliberately not captured.
            for n, line in safe_lines(
                [v.split("，callback ")[0] for v in content], first
            ):
                if re.fullmatch(
                    r"[-*] 认证：Authelia OIDC \(`auth\.lucene\.cc`\)", line
                ):
                    auths = [v for k, v in self.services.items() if AUTH.fullmatch(k)]
                    if len(auths) == 1:
                        self.components[app]["Authelia"] = self.link(
                            app, "depends_on", auths[0], ref(self.source, title, n)
                        )
                    else:
                        self.pending.append(
                            {"reason": "ambiguous authentication provider", "line": n}
                        )

    def cloud(self, doc, title, lines, first):
        for n, line in safe_lines(lines, first):
            if m := CLOUD.match(line):
                ev = ref(self.source, title, n)
                dist = self.add(
                    "resource",
                    m[2],
                    m[1],
                    ev,
                    resource_type="cloudfront_distribution",
                    provider="AWS",
                    provider_id=m[1],
                )
                route = self.add("route", m[2] + " → " + m[3], m[1] + ":" + m[3], ev)
                self.link(dist, "documented_by", doc, ev)
                self.link(route, "handled_by", dist, ev)
                for domain, kind in [(m[2], "routed_by"), (m[3], "forwards_to")]:
                    uid = "domain:devops:" + domain
                    if uid not in self.nodes:
                        uid = self.add("domain", domain, domain, ev)
                    if kind == "routed_by":
                        self.link(uid, kind, route, ev)
                    else:
                        self.link(route, kind, uid, ev)

    def resolve(self, item):
        h = item["host"]
        title = h + " - " + item["name"]
        app = self.services.get(title) or self.services.get(
            item["name"] + " (" + h + ")"
        )
        if not app or self.placements[app] != self.hosts.get(h):
            raise ValueError("Review service identity: " + title)
        return app

    def compose(self, item, source):
        app = self.resolve(item)
        config = verify.collect(path=source["path"])
        deps = config["depends_on"].get(item["root"])
        if deps != sorted(item["deps"]):
            self.pending.append(
                dict(reason="Compose mapping drift", source=source["source_id"])
            )
            return
        ev = self.nodes[app]["evidence"][0]
        for key, name in item["deps"].items():
            cv = dict(
                source_id=source["source_id"],
                path=source["path"],
                file_sha256=source["hash"],
                field=f"services.{item['root']}.depends_on.{key}",
            )
            if name in self.components[app]:
                self.components[app][name]["evidence"].append(cv)
            else:
                self.resource(app, name, TYPES[name], ev, config=cv)

    def observe(self, item, stamp):
        app = self.resolve(item)
        obs = verify.collect(host=item["host"], directory=item["directory"])
        root = item["root"]
        good = obs["depends_on"].get(root) == sorted(item["deps"]) and all(
            obs["containers"].get(k) == name and name in self.components[app]
            for k, name in item["deps"].items()
        )
        running = {root, *item["deps"]}.issubset(obs["running"])
        if not good or not running:
            self.pending.append(dict(reason="runtime/config drift", app=app))
        return dict(
            app=app, at=stamp, config_matched=good, running_matched=running, **obs
        )


def page_matches(graph, doc, scope):
    """Only allowlisted IDs and line numbers can enter the cache."""
    if scope == "ledger":
        current = None
    else:
        current = graph.services.get(scope)
    matches = {}
    lines = doc["text"].splitlines()
    if scope != "ledger":
        # Do not mistake a reference to example files for the runtime declaration.
        lines = [
            "运行配置裁剪到 " + s.partition("；运行配置裁剪到 ")[2]
            if "；运行配置裁剪到 " in s
            else s
            for s in lines
        ]
    for n, line in safe_lines(lines):
        if scope == "ledger" and line.startswith("#"):
            current = graph.services.get(line.lstrip("# ").replace("`", ""))
        if not current:
            continue
        for name in graph.components[current]:
            if scope == "ledger":
                component = COMPONENT.fullmatch(line)
                storage = STORAGE.fullmatch(line)
                hit = (component and component[2] == name) or (
                    storage and storage[2] == name
                )
            else:
                hit = line.startswith("运行配置裁剪到 ") and re.search(
                    r"(?<![\w-])" + re.escape(name) + r"(?![\w-])", line, re.I
                )
            if hit:
                matches.setdefault((current, name), n)
    return [(a, b, n) for (a, b), n in matches.items()]


def attach_page(graph, doc, scope, cache, rule_hash, stamp):
    uid = doc["id"]
    sha = digest(doc["text"].encode())
    key = digest(json.dumps([uid, sha, scope, rule_hash]).encode())
    hit = key in cache
    if not hit:
        cache[key] = page_matches(graph, doc, scope)
    uri = "https://outline.lucene.cc/doc/" + uid
    ev = dict(
        source_id="devops",
        uri=uri,
        file_sha256=sha,
        recorded_at=stamp,
        verification_scope="Outline revision " + doc["revision"],
    )
    links = cache[key]
    if links:
        page = graph.add("document", "Outline / " + scope, uid, ev, url=uri)
        for app, name, n in links:
            link = graph.components[app][name]
            evidence = dict(ev, line_start=n, line_end=n)
            link["evidence"].append(evidence)
            graph.link(link["to_id"], "documented_by", page, evidence)
    else:
        graph.pending.append(dict(reason="unmapped Outline document", id=uid))
    return dict(
        id=uid, revision=doc["revision"], hash=sha, matched=len(links), cached=hit
    )
