"""Read Outline documents in memory via its fixed, read-only MCP workflow."""

import http.client
import json
import os
from pathlib import Path
import shlex
from uuid import UUID


def _token():
    token = os.environ.get("OUTLINE_API_TOKEN")
    if not token:
        path = Path(os.environ.get("OUTLINE_MCP_ENV_FILE", "~/.config/outline-mcp/env"))
        try:
            for line in path.expanduser().read_text(encoding="utf-8").splitlines():
                key, _, value = line.strip().removeprefix("export ").partition("=")
                if key == "OUTLINE_API_TOKEN":
                    (token,) = shlex.split(value, comments=True)
                    break
        except (OSError, ValueError):
            raise RuntimeError("Cannot read Outline MCP credential file") from None
    if not token or not token.isascii() or not token.isprintable() or " " in token:
        raise RuntimeError("Missing or invalid OUTLINE_API_TOKEN")
    return token


class _Client:
    def __init__(self):
        self.headers = {
            "Authorization": "Bearer " + _token(),
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
        }
        self.seq = 0
        info = self.rpc(
            "initialize",
            {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": {"name": "cmdb-relations", "version": "1"},
            },
        )
        self.headers["MCP-Protocol-Version"] = info["protocolVersion"]
        self.rpc("notifications/initialized", {})

    def rpc(self, method, params):
        req = {"jsonrpc": "2.0", "method": method, "params": params}
        if method != "notifications/initialized":
            self.seq += 1
            req["id"] = self.seq
        # Do not follow redirects or pass credentials to a configurable URL.
        conn = http.client.HTTPSConnection("outline.lucene.cc", timeout=20)
        try:
            conn.request("POST", "/mcp", json.dumps(req), self.headers)
            response = conn.getresponse()
            if response.status not in (200, 202):
                raise RuntimeError(f"Outline MCP HTTP {response.status}")
            if session := response.getheader("Mcp-Session-Id"):
                self.headers["Mcp-Session-Id"] = session
            if "id" not in req:
                return
            body = response.read(8 * 1024 * 1024 + 1)
            if len(body) > 8 * 1024 * 1024:
                raise RuntimeError("Outline MCP response exceeds 8 MiB")
            if "text/event-stream" in response.getheader("Content-Type", ""):
                # Outline sends one JSON-RPC result as a finite SSE stream.
                body = b"\n".join(
                    line[5:] for line in body.splitlines() if line.startswith(b"data:")
                )
            message = json.loads(body)
            if (
                message.get("id") != self.seq
                or "error" in message
                or message["result"].get("isError")
            ):
                raise RuntimeError("Outline MCP request failed")
            return message["result"]
        finally:
            conn.close()

    def call(self, name, **arguments):
        if name not in ("list_documents", "fetch"):
            raise ValueError("Unsupported Outline tool")
        result = self.rpc("tools/call", {"name": name, "arguments": arguments})
        return [part["text"] for part in result["content"] if part["type"] == "text"]


def _references(client, queries, ids, limit):
    yield from dict.fromkeys(ids)
    for query in dict.fromkeys(queries):
        if not query.strip():
            raise ValueError("Empty Outline search")
        for text in client.call("list_documents", query=query, limit=limit):
            row = json.loads(text)
            if row != []:  # Outline's no-match response is a single text block.
                yield str(UUID(row["document"]["id"]))


def iter_documents(queries, ids, limit):
    """Yield at most limit unique documents. Prefer explicit IDs over search results."""
    if not queries and not ids:
        return
    if not 1 <= limit <= 100:
        raise ValueError("Outline limit must be between 1 and 100")
    seen = set()
    try:
        client = _Client()
        for ref in _references(client, queries, ids, limit):
            if ref in seen:
                continue
            metadata, *parts = client.call("fetch", resource="document", id=ref)
            doc = json.loads(metadata)["document"]
            identifier = str(UUID(doc["id"]))
            if isinstance(ref, str) and len(ref) == 36 and identifier != str(UUID(ref)):
                raise RuntimeError("Unexpected Outline document identity")
            if identifier in seen:
                continue
            if (
                not parts
                or not isinstance(doc["title"], str)
                or doc["revision"] is None
            ):
                raise RuntimeError("Incomplete Outline document")
            seen.add(identifier)
            record = {
                "id": identifier,
                "revision": str(doc["revision"]),
                "title": doc["title"],
                "text": "\n".join(parts),
            }
            yield record
            if len(seen) >= limit:
                return
    except (
        OSError,
        http.client.HTTPException,
        ValueError,
        TypeError,
        KeyError,
        AttributeError,
    ):
        # Keep error responses, document content and credential values out of logs.
        raise RuntimeError("Cannot retrieve Outline MCP documents") from None
