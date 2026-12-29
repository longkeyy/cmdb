"""Read-only, allowlisted Compose observations for document cross-checks."""

import hashlib
import json
from pathlib import Path
import re
import shlex
import subprocess


# Only these fields may leave the probe. No environment, commands, logs or volumes.
_NAME = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}")
_HOST = re.compile(r"(?:[A-Za-z0-9_][A-Za-z0-9_.-]*@)?[A-Za-z0-9][A-Za-z0-9_.-]*")
_KNOWN = Path(__file__).resolve().parents[2] / "ansible/ssh_access/known_hosts"


def _name(value):
    if not isinstance(value, str) or not _NAME.fullmatch(value):
        raise ValueError("Invalid or unresolved Compose identifier")
    return value


def _probe(host, directory, command):
    args = [
        "ssh", "-nT", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes",
        "-oConnectTimeout=8", "-oUpdateHostKeys=no", "-oClearAllForwardings=yes",
        "-oForwardAgent=no", "-oControlPath=none",
        f'-oUserKnownHostsFile="{_KNOWN}" ~/.ssh/known_hosts',
        "--", host, f"cd {shlex.quote(directory)} && docker compose {command}",
    ]
    try:
        return subprocess.run(args, capture_output=True, check=True, timeout=30).stdout
    except (OSError, subprocess.SubprocessError):
        raise ValueError("Compose SSH probe failed. Check host keys, directory and access") from None


def _project(config, running):
    services = config.get("services") if isinstance(config, dict) else None
    if not isinstance(services, dict) or not services:
        raise ValueError("Expected a Compose services mapping")
    dependencies, containers = {}, {}
    for service, spec in services.items():
        _name(service)
        if not isinstance(spec, dict):
            raise ValueError("Invalid Compose service")
        if "container_name" in spec:
            containers[service] = _name(spec["container_name"])
        deps = spec.get("depends_on", [])
        if isinstance(deps, dict):
            # Optional dependencies must not become required links.
            if any(not isinstance(d, dict) or
                   not isinstance(d.get("required", True), bool) for d in deps.values()):
                raise ValueError("Invalid Compose dependency")
            deps = [k for k, d in deps.items() if d.get("required", True)]
        if not isinstance(deps, list):
            raise ValueError("Invalid Compose depends_on")
        dependencies[service] = sorted({_name(d) for d in deps})
        if any(d not in services or d == service for d in dependencies[service]):
            raise ValueError("Unresolved Compose dependency")
    if running is not None:
        running = sorted({_name(s) for s in running if s})
        if not set(running).issubset(services):
            raise ValueError("Running services differ from Compose project")
    result = {"depends_on": dependencies, "containers": containers, "running": running}
    result["hash"] = hashlib.sha256(json.dumps(result, sort_keys=True).encode()).hexdigest()
    return result


def collect(path=None, host=None, directory=None):
    """Read one local YAML file or query an explicitly trusted SSH target.

    Local files are parsed literally, without evaluating interpolation or includes.
    A running container does not by itself verify application health or traffic.
    """
    if path is not None and host is None and directory is None:
        import yaml

        class ComposeLoader(yaml.SafeLoader):
            # Duplicate service keys can silently change the graph in PyYAML.
            def construct_mapping(self, node, deep=False):
                seen = set()
                for key, _ in node.value:
                    if not isinstance(key, yaml.ScalarNode) or key.value in seen:
                        raise ValueError("Invalid or duplicate Compose mapping key")
                    seen.add(key.value)
                return super().construct_mapping(node, deep=deep)

        try:
            config = yaml.load(Path(path).read_bytes(), Loader=ComposeLoader)
        except (OSError, yaml.YAMLError, UnicodeError):
            raise ValueError("Cannot read Compose YAML") from None
        if isinstance(config, dict):
            services = config.get("services")
            if "include" in config or (isinstance(services, dict) and any(
                    isinstance(s, dict) and "extends" in s for s in services.values())):
                raise ValueError("Use rendered Compose config for include or extends")
        return _project(config, None)

    if (path is not None or not isinstance(host, str) or not _HOST.fullmatch(host)
            or not isinstance(directory, str)
            or not re.fullmatch(r"(?:/[A-Za-z0-9_.-]+)+/?", directory)
            or ".." in directory.split("/")):
        raise ValueError("Choose a file or a trusted SSH host and absolute directory")
    try:
        config = json.loads(_probe(host, directory, "config --format json"))
        running = _probe(host, directory, "ps --status running --services").decode().splitlines()
    except (json.JSONDecodeError, UnicodeError):
        raise ValueError("Invalid Compose output") from None
    return _project(config, running)
