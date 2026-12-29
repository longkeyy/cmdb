#!/usr/bin/env python3
"""Authorize a single CMDB MCP client using the OAuth device flow."""

import argparse
import json
import os
import subprocess
import sys
import time
from http.client import HTTPException
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import urlopen

ORIGIN = "https://cmdb.lucene.cc"
GRANT = "urn:ietf:params:oauth:grant-type:device_code"


def post(path, timeout=20, **fields):
    body = urlencode(dict(client_id="cmdb-cli", **fields)).encode()
    try:
        with urlopen(ORIGIN + path, data=body, timeout=timeout) as response:
            result = json.load(response)
    except HTTPError as error:
        with error:
            result = json.load(error)
        if not isinstance(result, dict) or not result.get("error"):
            raise
    except URLError as error:
        if isinstance(error.reason, TimeoutError):
            raise TimeoutError from error
        raise
    if not isinstance(result, dict):
        raise ValueError
    return result


def authorize():
    start = time.monotonic()
    grant = post("/oauth/device/code")
    deadline = start + int(grant["expires_in"])
    interval = max(1, int(grant.get("interval", 5)))
    uri, code, device = grant["verification_uri"], grant["user_code"], grant["device_code"]
    if not all(isinstance(v, str) and v and v.isprintable() for v in (uri, code, device)):
        raise ValueError
    if not uri.startswith(ORIGIN + "/"):
        raise ValueError
    print(f"Open {uri} and enter {code}", file=sys.stderr, flush=True)

    while time.monotonic() + interval < deadline:
        time.sleep(interval)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            break
        try:
            result = post("/oauth/token", min(20, remaining), grant_type=GRANT, device_code=device)
        except TimeoutError:
            interval *= 2
            continue
        error = result.get("error")
        if error == "slow_down":
            interval += 5
        elif error == "expired_token":
            break
        elif error == "access_denied":
            sys.exit("CMDB authorization denied.")
        elif error is None:
            token = result["access_token"]
            if not isinstance(token, str) or not token or not token.isprintable():
                raise ValueError
            return token
        elif error != "authorization_pending":
            raise ValueError
    sys.exit("CMDB device code expired. Run the command again.")


def main():
    parser = argparse.ArgumentParser(
        description="Authorize CMDB MCP and run one command with CMDB_TOKEN in its environment.",
        usage="%(prog)s -- COMMAND [ARG ...]",
        epilog="Access lasts up to 10 minutes. Example: %(prog)s -- codex",
    )
    parser.add_argument("command", nargs=argparse.REMAINDER, help="MCP client and its arguments")
    command = parser.parse_args().command
    if command[:1] == ["--"]:
        command = command[1:]
    if not command:
        parser.error("a command is required")
    if os.path.basename(command[0]) == "codex":
        command[1:1] = ["-c", 'mcp_servers.cmdb.url="https://cmdb.lucene.cc/mcp"',
                        "-c", 'mcp_servers.cmdb.bearer_token_env_var="CMDB_TOKEN"']
    try:
        token = authorize()
    except (HTTPException, OSError, ValueError, TypeError, KeyError, OverflowError):
        sys.exit("CMDB authorization failed. Check connectivity and server configuration.")
    try:
        result = subprocess.run(command, env=dict(os.environ, CMDB_TOKEN=token))
    except OSError:
        sys.exit("Unable to start the requested command.")
    return result.returncode if result.returncode >= 0 else 128 - result.returncode


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
