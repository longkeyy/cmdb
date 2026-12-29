package transport

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotRoundTripLargeAuditRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snapshot")
	data := map[string]any{"manifest": map[string]any{}, "metadata": map[string]any{}, "entities": []any{}, "relations": []any{}, "changes": []any{map[string]any{"id": "large", "diff": strings.Repeat("x", 9<<20)}}}
	if err := writeSnapshot(dir, data); err != nil {
		t.Fatal(err)
	}
	read, err := readSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	changes := read["changes"].([]any)
	if len(changes) != 1 || len(changes[0].(map[string]any)["diff"].(string)) != 9<<20 {
		t.Fatal("large audit receipt did not survive export and restore")
	}
}
