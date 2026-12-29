#!/bin/sh
set -eu
CMDB_MODULE_DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
CMDB_NATIVE_DIR="$CMDB_MODULE_DIR/.cache/native"
if [ ! -f "$CMDB_NATIVE_DIR/lbug.h" ]; then
    python3 "$CMDB_MODULE_DIR/scripts/setup-native.py" >&2
fi
cd "$CMDB_MODULE_DIR"
export CGO_ENABLED=1
export CGO_CFLAGS="-I$CMDB_NATIVE_DIR ${CGO_CFLAGS:-}"
case "$(go env GOOS)" in
    windows)
        CMDB_NATIVE_DIR=$(cygpath -m "$CMDB_NATIVE_DIR")
        export CGO_CFLAGS="-I$CMDB_NATIVE_DIR"
        export CGO_LDFLAGS="-L$CMDB_NATIVE_DIR"
        ;;
    *) export CGO_LDFLAGS="-L$CMDB_NATIVE_DIR -Wl,-rpath,${CMDB_RPATH:-$CMDB_NATIVE_DIR} ${CGO_LDFLAGS:-}" ;;
esac
CMDB_GO_COMMAND=$1
shift
exec go "$CMDB_GO_COMMAND" -tags=system_ladybug "$@"
