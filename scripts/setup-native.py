#!/usr/bin/env python3
"""Fetch the pinned platform-specific Ladybug C API, with verified content hash."""
import hashlib
import io
from pathlib import Path
import platform
import tarfile
import urllib.request
import zipfile

VERSION = "0.17.0"
SHA256 = "f2acc15c9a90874aa25cebd49921080e44774525b061ec7189fae18d1878d018"
ROOT = Path(__file__).resolve().parents[1]
TARGET = ROOT / ".cache" / "native"
system = platform.system()
machine = platform.machine().lower()
library = "liblbug.dylib"
asset = "osx-arm64"
suffix = "tar.gz"
if system == "Windows" and machine in ("amd64", "x86_64"):
    asset = "windows-x86_64"
    library = "lbug_shared.dll"
    suffix = "zip"
    SHA256 = "4e00186f7634eb8688e1c0e77855ef302114b7ff289757bd5f33044850ccdfc5"
elif system == "Darwin" and machine == "x86_64":
    asset = "osx-x86_64"
    SHA256 = "8ab59121a1aadeaeeca1f855cfc4d3a596620a737461976e6e084f02c6cf5b0a"
elif system == "Linux" and machine in ("aarch64", "x86_64"):
    asset = "linux-" + machine
    library = "liblbug.so"
    SHA256 = {
        "aarch64": "a486000f7305cb601e3074eb06026e9eddcf3d7517df7bbc913d2d36e3108121",
        "x86_64": "f546b37616347533c5d08a38fd1c9f51bfe5e2c97c56d68582e07e675f546d4d",
    }[machine]
elif (system, machine) != ("Darwin", "arm64"):
    raise SystemExit("Unsupported Ladybug native platform")
if (TARGET / "verified.sha256").is_file() and (TARGET / "verified.sha256").read_text().strip() == SHA256:
    if (TARGET / library).is_file() and (TARGET / "lbug.h").is_file():
        print(TARGET)
        raise SystemExit(0)
url = f"https://github.com/LadybugDB/ladybug/releases/download/v{VERSION}/liblbug-{asset}.{suffix}"
request = urllib.request.Request(url, headers={"User-Agent": "cmdb-native-bootstrap"})
with urllib.request.urlopen(request, timeout=60) as response:
    payload = response.read(80 * 1024 * 1024)
if hashlib.sha256(payload).hexdigest() != SHA256:
    raise SystemExit("Ladybug native archive checksum mismatch")
TARGET.mkdir(parents=True, exist_ok=True)
if system == "Windows":
    with zipfile.ZipFile(io.BytesIO(payload)) as archive:
        for name in ("lbug.h", "lbug_shared.dll", "lbug_shared.lib"):
            (TARGET / name).write_bytes(archive.read(name))
else:
    with tarfile.open(fileobj=io.BytesIO(payload), mode="r:gz") as archive:
        for member in archive.getmembers():
            name = Path(member.name).name
            dylib = name == f"liblbug.so.{VERSION}" if system == "Linux" else name.startswith("liblbug") and name.endswith(".dylib")
            if (name not in {"lbug.h", "LICENSE"} and not dylib) or not member.isfile():
                continue
            source = archive.extractfile(member)
            if source is not None:
                (TARGET / (library if dylib else name)).write_bytes(source.read())
if not (TARGET / library).exists():
    raise SystemExit("Native archive did not contain expected shared library")
alias = TARGET / ("liblbug.so.0" if system == "Linux" else "liblbug.0.dylib")
if system != "Windows" and not alias.exists():
    alias.symlink_to(library)
(TARGET / "verified.sha256").write_text(SHA256 + "\n")
print(TARGET)
