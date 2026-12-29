import json
import unittest
from unittest.mock import patch

from extract import Graph, attach_page, digest
from pipeline import diff, document_ids, impact

TITLE = "192.0.2.1 - Example"
DB = "- Postgres：`example-postgres`"
SECRET = "SENSITIVE_SENTINEL"


def graph(lines, facts=(), category="structured"):
    g = Graph(
        dict(
            sources=[dict(source_id="devops", path="ledger.md", hash="0" * 64)],
            candidate=dict(
                entities=[
                    dict(
                        id="a",
                        name="Example",
                        kind="service",
                        evidence=[dict(heading=TITLE)],
                    ),
                    dict(id="h", kind="host", addresses=["192.0.2.1"]),
                ],
                relations=[dict(from_id="a", kind="runs_on", to_id="h")],
            ),
        )
    )
    g.ledger(
        [
            dict(
                source_id="devops",
                category=category,
                heading=TITLE,
                line_start=1,
                line_end=len(lines) + 1,
                entity_ids=["a"],
            )
        ],
        ["## " + TITLE, *lines],
        facts,
    )
    return g


class PipelineTest(unittest.TestCase):
    def test_omit_sensitive_historical_and_fences(self):
        g = graph(["~~~sh", DB, "~~~", "- Redis：`x-redis`，密码 " + SECRET, DB])
        self.assertEqual(len(g.components["a"]), 1)
        self.assertNotIn(SECRET, json.dumps(g.new))
        self.assertEqual(
            g.components["a"]["example-postgres"]["evidence"][0]["line_start"], 6
        )
        self.assertFalse(graph([DB, "- 当前状态：docker compose stop"]).links)
        self.assertFalse(graph([DB], category="sensitive_omitted").links)

    def test_manual_evidence_drift(self):
        facts = [
            dict(
                section=TITLE,
                line_sha256=digest(b"service uses PostgreSQL"),
                kind="uses",
                name="PostgreSQL",
                type="database",
            )
        ]
        self.assertEqual(
            graph(["service uses PostgreSQL"], facts).components["a"]["PostgreSQL"][
                "kind"
            ],
            "uses",
        )
        changed = graph(["no database"], facts)
        self.assertTrue(changed.pending)
        self.assertFalse(changed.links)

    def test_separate_runtime_and_config(self):
        g = graph([DB])
        with patch(
            "verify.collect",
            return_value={
                "depends_on": {"app": ["db"]},
                "containers": {"db": "example-postgres"},
                "running": ["app"],
            },
        ):
            obs = g.observe(
                dict(
                    host="192.0.2.1",
                    name="Example",
                    directory="/opt",
                    root="app",
                    deps={"db": "example-postgres"},
                ),
                "sample",
            )
        self.assertTrue(obs["config_matched"])
        self.assertFalse(obs["running_matched"])
        self.assertTrue(g.pending)

    def test_writer_does_not_assert_placement(self):
        g = graph(
            ["writer sends events"],
            [
                dict(
                    section=TITLE,
                    line_sha256=digest(b"writer sends events"),
                    name="stream",
                    kind="uses",
                    type="queue",
                    writer="worker",
                )
            ],
        )
        kinds = [link["kind"] for link in g.links.values()]
        self.assertIn("feeds_into", kinds)
        self.assertNotIn("runs_on", kinds)

    def test_identity_and_cache(self):
        g = graph([DB])
        doc = dict(
            id="doc", text="## " + TITLE + "\n" + DB + "\n" + SECRET, revision="2"
        )
        cache = {}

        def match(rule="a"):
            return attach_page(g, doc, "ledger", cache, rule, "2026-12-28")

        self.assertEqual(match()["matched"], 1)
        self.assertTrue(match()["cached"])
        self.assertFalse(match("b")["cached"])
        doc["text"] = "## Other\n" + DB
        self.assertEqual(match()["matched"], 0)
        self.assertNotIn(SECRET, json.dumps(cache))

    @patch("verify.collect", return_value={"depends_on": {"app": ["other"]}})
    def test_compose_drift(self, _):
        g = graph([])
        item = dict(
            host="192.0.2.1", name="Example", root="app", deps={"db": "PostgreSQL"}
        )
        g.compose(item, dict(path="config", source_id="c"))
        self.assertTrue(g.pending)
        self.assertFalse(g.links)
        with self.assertRaises(ValueError):
            g.resolve(dict(item, host="192.0.2.2"))

    def test_remap(self):
        def doc(uid, name):
            return dict(id=uid, name=name, kind="document", source_id="devops")

        a, b = doc("old", "A"), doc("new", "A")
        prev = dict(entities=[a], relations=[])
        curr = dict(entities=[b, doc("old", "B")], relations=[])
        ids = document_ids(prev, curr)
        self.assertEqual(ids["new"], "old")
        self.assertNotEqual(ids["old"], "old")
        self.assertEqual(diff(prev, curr)["moved_sections"], {"old": "new"})
        with self.assertRaises(ValueError):
            document_ids(prev, dict(entities=[a, b]))

    def test_impact_is_bounded_by_visited_not_all_edge_types(self):
        nodes = [
            dict(id=k, name=k, status="stopped" if k == "s" else "active")
            for k in "habcs"
        ]
        edges = [
            dict(from_id=f, to_id=t, kind=k, status="active")
            for f, t, k in [
                ("a", "h", "runs_on"),
                ("s", "h", "runs_on"),
                ("b", "a", "depends_on"),
                ("a", "b", "uses"),
                ("c", "b", "feeds_into"),
            ]
        ]
        self.assertEqual(
            [r["id"] for r in impact(dict(entities=nodes, relations=edges), "h")],
            ["a", "b"],
        )
