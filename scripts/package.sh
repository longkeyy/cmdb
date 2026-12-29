#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?release version required}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
os=$(go env GOOS)
arch=$(go env GOARCH)
name="cmdb_${version}_${os}_${arch}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p dist "$tmp/package" "$tmp/check"
python3 scripts/setup-native.py
bash scripts/build-fts.sh
cp .cache/native/libfts.lbug_extension "$tmp/package/"
exe=cmdb
case "$os" in
    linux) export CMDB_RPATH='$ORIGIN'; lib=liblbug.so.0 ;;
    darwin) export CMDB_RPATH=@executable_path; lib=liblbug.0.dylib ;;
    windows) exe=cmdb.exe; lib=lbug_shared.dll ;;
    *) exit 2 ;;
esac
sh scripts/go.sh build -trimpath -ldflags="-s -w" -o "$tmp/package/$exe" ./cmd/cmdb
cp -L ".cache/native/$lib" "$tmp/package/"
cp README.md REMOTE.md scripts/licenses/LadybugDB.txt "$tmp/package/"
if [[ "$os" == windows ]]; then
    python3 -m zipfile -c "dist/$name.zip" "$tmp/package/"*
    python3 -m zipfile -e "dist/$name.zip" "$tmp/check"
else
    tar -czf "dist/$name.tar.gz" -C "$tmp/package" .
    tar -xzf "dist/$name.tar.gz" -C "$tmp/check"
fi
"$tmp/check/$exe" --help
"$tmp/check/$exe" init --db "$tmp/test.lbdb"
