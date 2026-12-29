#!/usr/bin/env bash
# Keep the entry point last so an incomplete download cannot start installation.
install_cmdb() (
    set -euo pipefail
    umask 077
    fail() { printf 'CMDB: %s\n' "$*" >&2; exit 1; }
    case "$(uname -s)" in
        Darwin) os=darwin; library=liblbug.0.dylib ;;
        Linux) os=linux; library=liblbug.so.0 ;;
        *) fail 'Use install.ps1 on Windows.' ;;
    esac
    case "$(uname -m)" in
        arm64|aarch64) arch=arm64 ;;
        amd64|x86_64) arch=amd64 ;;
        *) fail 'Expected amd64 or arm64.' ;;
    esac
    base=https://github.com/longkeyy/cmdb/releases
    version=${CMDB_VERSION:-latest}
    source=${CMDB_DOWNLOAD_DIR:-}
    if [[ -n "$source" ]]; then
        source=$(cd "$source" && pwd)
    fi
    root="$HOME/.local/lib/cmdb"
    bin="$HOME/.local/bin"
    link="$bin/cmdb"
    mkdir -p "$root" "$bin"
    if [[ -L "$link" ]]; then
        [[ $(readlink "$link") == "$root/"*/cmdb ]] || fail "Unmanaged link: $link"
    elif [[ -e "$link" ]]; then
        fail "Existing file: $link"
    fi
    mkdir "$root/.lock" 2>/dev/null || fail "Check installation lock: $root/.lock"
    trap 'rmdir "$root/.lock"' EXIT
    tmp=$(mktemp -d "$root/.install.XXXXXXXX")
    trap 'rm -rf "$tmp"; rmdir "$root/.lock"' EXIT
    fetch() {
        if [[ -n "$source" ]]; then
            cp "$source/$1" "$tmp/$1"
        else
            curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 "$url/$1" -o "$tmp/$1"
        fi
    }
    if [[ "$version" == latest ]]; then
        url="$base/latest/download"
        fetch SHA256SUMS
        version=$(awk -v suffix="_${os}_${arch}.tar.gz" '
            index($2,"cmdb_")==1 && substr($2,length($2)-length(suffix)+1)==suffix {
                split($2,fields,"_"); print fields[2]
            }' "$tmp/SHA256SUMS")
    fi
    [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'Expected a released version X.Y.Z.'
    url="$base/download/$version"
    archive="cmdb_${version}_${os}_${arch}.tar.gz"
    if [[ ! -f "$tmp/SHA256SUMS" ]]; then fetch SHA256SUMS; fi
    expected=$(awk -v file="$archive" '$2 == file {print $1}' "$tmp/SHA256SUMS")
    [[ "$expected" =~ ^[0-9a-f]{64}$ ]] || fail "No unique checksum for $archive"
    fetch "$archive"
    if command -v sha256sum >/dev/null; then
        actual=$(sha256sum < "$tmp/$archive")
    else
        actual=$(shasum -a 256 < "$tmp/$archive")
    fi
    [[ ${actual%% *} == "$expected" ]] || fail 'SHA-256 mismatch'
    mkdir "$tmp/package"
    tar -xzf "$tmp/$archive" -C "$tmp/package"
    for file in cmdb "$library" libfts.lbug_extension; do
        [[ -s "$tmp/package/$file" ]] || fail "Missing $file"
    done
    "$tmp/package/cmdb" --help >/dev/null
    dest="$root/$version-$os-$arch-${expected:0:12}"
    if [[ -e "$dest" ]]; then
        diff -qr "$tmp/package" "$dest" >/dev/null || fail "Existing installation differs: $dest"
    else
        mv "$tmp/package" "$dest"
    fi
    "$dest/cmdb" --help >/dev/null
    ln -s "$dest/cmdb" "$tmp/cmdb"
    mv -f "$tmp/cmdb" "$link"
    printf 'Installed CMDB %s at %s\n' "$version" "$link"
    case ":$PATH:" in
        *":$bin:"*) return ;;
    esac
    line='export PATH="$HOME/.local/bin:$PATH"'
    case "${SHELL:-}" in
        */zsh) profile="${ZDOTDIR:-$HOME}/.zshrc" ;;
        */bash) profile="$HOME/.bashrc" ;;
        *) profile='' ;;
    esac
    if [[ -n "$profile" && ${CMDB_NO_MODIFY_PATH:-0} != 1 ]]; then
        if ! grep -Fqx "$line" "$profile" 2>/dev/null; then
            printf '\n%s\n' "$line" >> "$profile"
        fi
        printf 'PATH configured in %s.\n' "$profile"
    fi
    printf 'For this terminal run: %s\n' "$line"
)
install_cmdb
