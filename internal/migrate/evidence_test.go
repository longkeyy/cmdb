package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEvidenceAndReviewedPlacement(t *testing.T) {
	dir := t.TempDir()
	ledger, config := filepath.Join(dir, "ledger.md"), filepath.Join(dir, "config")
	if err := os.WriteFile(ledger, []byte("## 192.0.2.1 - App\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("SECRET_SENTINEL"), 0600); err != nil {
		t.Fatal(err)
	}
	m := Manifest{Sources: []Source{{ID: "ledger", Project: "devops", Kind: "markdown", Path: ledger}, {ID: "settings", Project: "devops", Kind: "evidence", Path: config}}}
	target := filepath.Join(dir, "new")
	p, err := Build(m, target)
	if err != nil || len(p.Conflicts) != 1 || Verify(p, target) == nil {
		t.Fatal(err, p.Conflicts)
	}
	m.Reviews = []Review{{Key: "placement:ledger:192.0.2.1 - App", Decision: "retain_reference", Reason: "Not registered"}}
	p, err = Build(m, target)
	if err != nil || Verify(p, target) != nil || bytes.Contains(encoded(p), []byte("SECRET_SENTINEL")) || len(p.Candidate["entities"].([]any)) != 1 {
		t.Fatal(err, p.Conflicts)
	}
	if err := os.WriteFile(config, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if Verify(p, target) == nil {
		t.Fatal("accepted changed configuration")
	}
}

func TestDocumentIDs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.md")
	if err := os.WriteFile(path, []byte("# Hosts\n\n|IP|主机名|\n|---|---|\n|192.0.2.3|App|\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m := Manifest{Sources: []Source{{ID: "ledger", Project: "devops", Kind: "markdown", Path: path}}, DocumentIDs: map[string]string{"document:ledger:section:1": "document:ledger:section:99"}}
	target := filepath.Join(dir, "new")
	p, err := Build(m, target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(encoded(p.Candidate["relations"]), []byte("document:ledger:section:99")) {
		t.Fatal("broken document reference")
	}
	m.DocumentIDs["document:ledger:section:1"] = "document:another:section:1"
	if _, err = Build(m, target); err == nil {
		t.Fatal("cross-source ID accepted")
	}
}

func TestStoppedService(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hosts.md")
	if err := os.WriteFile(path, []byte("# Hosts\n\n|IP|主机名|\n|---|---|\n|192.0.2.3|App|\n\n## 192.0.2.3 - Sample\n- 当前状态（2026-12-28）：已执行 `docker compose stop`，两个容器均 Exited (0)。\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := Build(Manifest{Sources: []Source{{ID: "ledger", Project: "devops", Kind: "markdown", Path: path}}}, filepath.Join(dir, "new"))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range p.Candidate["entities"].([]any) {
		r := item.(Record)
		if r["name"] == "Sample" && r["status"] == "stopped" {
			return
		}
	}
	t.Fatal("stop declaration ignored")
}
