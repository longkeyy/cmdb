import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

if __package__:
    from .verify import collect
else:
    from verify import collect


class VerificationTests(unittest.TestCase):
    def local(self, data):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, "compose.yaml")
            path.write_text(data)
            return collect(path=path)

    def test_local_allowlist(self):
        config = """services:
  web:
    depends_on: [db]
    environment: {DB_PASSWORD: never-reveal}
  db:
    container_name: web-db
    depends_on:
      cache: {condition: service_healthy, required: false}
      lookup: {condition: service_started}
  cache: {}
  lookup: {}
"""
        data = self.local(config)
        self.assertIsNone(data["running"])
        self.assertEqual(data["containers"], {"db": "web-db"})
        self.assertEqual(data["depends_on"]["web"], ["db"])
        self.assertEqual(data["depends_on"]["db"], ["lookup"])
        self.assertNotIn("never-reveal", str(data))
        self.assertEqual(data, self.local(config.replace("never-reveal", "changed")))
        self.assertNotEqual(data["hash"], self.local(config.replace("[db]", "[cache]"))["hash"])

    def test_reject_invalid_inputs(self):
        for source in ["services: []", "services: [never-reveal", "include: x",
                       "services: {web: {depends_on: [unknown]}}",
                       "services: {web: {extends: other}}",
                       "services: {web: {}, web: {}}",
                       "services: {web: {depends_on: [web]}}",
                       "services: {web: {container_name: '${NAME}'}}",
                       "services: {web: {depends_on: {db: bad}}}"]:
            with self.subTest(source=source), self.assertRaises(ValueError) as caught:
                self.local(source)
            self.assertNotIn("never-reveal", str(caught.exception))

    @patch("subprocess.run")
    def test_reject_injection_and_ambiguous_sources(self, run):
        for host, directory in [("-oProxyCommand=x", "/app"), ("host", "/a/../b"),
                                ("host", "/app;rm"), ("host", "dir"), ("x y", "/path")]:
            with self.assertRaises(ValueError):
                collect(host=host, directory=directory)
        with self.assertRaises(ValueError):
            collect(path="compose.yml", host="host", directory="/app")
        run.assert_not_called()

    @patch("subprocess.run")
    def test_remote_read_only(self, run):
        config = {"services": {"api": {"environment": {"KEY": "never-reveal"},
                                       "depends_on": {"db": {}}}, "db": {}}}
        run.side_effect = [subprocess.CompletedProcess([], 0, json.dumps(config).encode()),
                           subprocess.CompletedProcess([], 0, b"api\n")]
        data = collect(host="target", directory="/app")
        self.assertNotIn("never-reveal", str(data))
        self.assertEqual(data["running"], ["api"])
        self.assertEqual(data["depends_on"]["api"], ["db"])
        self.assertEqual([c.args[0][-1] for c in run.call_args_list],
                         ["cd /app && docker compose config --format json",
                          "cd /app && docker compose ps --status running --services"])
        for call in run.call_args_list:
            self.assertIn("-oStrictHostKeyChecking=yes", call.args[0])
            self.assertTrue(call.kwargs["capture_output"])

    @patch("subprocess.run")
    def test_remote_failure_is_sanitized(self, run):
        run.side_effect = subprocess.CalledProcessError(1, "never-reveal", stderr=b"secret")
        with self.assertRaises(ValueError) as caught:
            collect(host="target", directory="/app")
        self.assertNotIn("never-reveal", str(caught.exception))


if __name__ == "__main__":
    unittest.main()
