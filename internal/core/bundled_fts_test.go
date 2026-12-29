package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundledFTS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app directory")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(dir, "cmdb")
	if path, err := bundledFTS(executable); err != nil || path != "" {
		t.Fatalf("missing extension: %q %v", path, err)
	}
	extension := filepath.Join(dir, "libfts.lbug_extension")
	if err := os.WriteFile(extension, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if path, err := bundledFTS(executable); err != nil || path != filepath.ToSlash(extension) {
		t.Fatalf("bundled extension: %q %v", path, err)
	}
	unsafe := dir + "'"
	if err := os.Rename(dir, unsafe); err != nil {
		t.Fatal(err)
	}
	if _, err := bundledFTS(filepath.Join(unsafe, "cmdb")); err == nil {
		t.Fatal("accepted unsafe literal")
	}
}
