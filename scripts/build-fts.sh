#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
root="$PWD/.cache/fts"
mkdir -p "$root"
cd "$root"
fetch() {
    curl -fLsS --retry 3 "$1" -o "$2"
    python3 - "$2" "$3" <<'PY'
import hashlib, pathlib, sys
if hashlib.sha256(pathlib.Path(sys.argv[1]).read_bytes()).hexdigest() != sys.argv[2]:
    raise SystemExit("FTS source checksum mismatch")
PY
}
fetch https://codeload.github.com/LadybugDB/ladybug/tar.gz/refs/tags/v0.17.0 lbug.tar.gz 143a1e9559d401589120dd6437b817c7e971990caa64c6270bca388412fde733
fetch https://codeload.github.com/ladybugdb/extensions/tar.gz/6b8d2399c0109183869599540abc8448a8c8dcf1 ext.tar.gz 395f23e17c4b8d2bfd824618a15448cfe9722b56498cea356bfc0549385d9b8e
tar xf lbug.tar.gz --strip-components=1
tar xf ext.tar.gz -C extension --strip-components=1
# MSVC requires the engine at link time. Use the matching upstream static
# archive to avoid recompiling the entire database with a different toolset.
if [[ "$(go env GOOS)" == windows ]]; then
    fetch https://github.com/LadybugDB/ladybug/releases/download/v0.17.0/liblbug-static-windows-x86_64.zip static.zip f45cb4ede843ebe6b2c84bed438200ccc67012ce373ffec389b484b2ffb4c28e
    python3 -c 'import zipfile; zipfile.ZipFile("static.zip").extract("lbug.lib")'
    sed -i 's/PRIVATE lbug)/PRIVATE "${PROJECT_SOURCE_DIR}\/lbug.lib" ws2_32)/' extension/CMakeLists.txt
fi
cmake -S . -B build -G Ninja -DBUILD_SHELL=OFF -DBUILD_EXTENSIONS=fts -DCMAKE_BUILD_TYPE=Release -DCMAKE_POLICY_VERSION_MINIMUM=3.5
cmake --build build --target lbug_fts_extension --parallel 4
cp extension/fts/build/libfts.lbug_extension ../native/
