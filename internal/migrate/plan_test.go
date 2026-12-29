package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestStructuralPlanSecretOmissionAndHashPreconditions(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "cmdb.md")
	content := "# Inventory\n\n## Hosts\n\n| IP | 主机名 |\n|---|---|\n|192.168.3.16|app|\n\n## API Token\n\n|服务|Token|\n|---|---|\n|demo|PRIVATE_TOKEN_SENTINEL|\n\n## 192.168.3.16 - Demo\n\n```sh\n# not a heading\nexport SECRET=CODE_SECRET_SENTINEL\n```\n\n## 0. 生产源原地初始化\nBUSINESS_SAMPLE_SENTINEL\n"
	if e := os.WriteFile(source, []byte(content), 0600); e != nil {
		t.Fatal(e)
	}
	p, e := Build(Manifest{Sources: []Source{{ID: "test", Path: source, Kind: "markdown", Project: "devops"}}}, filepath.Join(dir, "candidate.lbdb"))
	if e != nil {
		t.Fatal(e)
	}
	b := encoded(p)
	for _, secret := range []string{"PRIVATE_TOKEN_SENTINEL", "CODE_SECRET_SENTINEL", "BUSINESS_SAMPLE_SENTINEL", "not a heading"} {
		if bytes.Contains(b, []byte(secret)) {
			t.Fatalf("source content leaked: %s", secret)
		}
	}
	if len(p.Conflicts) != 0 || len(p.Coverage) != 5 {
		t.Fatal(p.Coverage, p.Conflicts)
	}
	if e = Verify(p, p.Target); e != nil {
		t.Fatal(e)
	}
	changed := p
	changed.Target = filepath.Join(dir, "different.lbdb")
	if Verify(changed, changed.Target) == nil {
		t.Fatal("changed plan accepted")
	}
	if e = os.WriteFile(source, []byte(content+"\nchanged\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if Verify(p, p.Target) == nil {
		t.Fatal("changed source accepted")
	}
}

func TestInventoryDiscrepanciesAndExplicitAddressMerge(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "cmdb.md")
	inventory := filepath.Join(dir, "hosts.yml")
	os.WriteFile(md, []byte("# Inventory\n\n## Hosts\n\n|IP|主机名|\n|---|---|\n|192.0.2.1|A|\n|192.0.2.2|B|\n|192.0.2.3|C|\n"), 0600)
	os.WriteFile(inventory, []byte("all:\n  hosts:\n    gateway:\n      ansible_host: 192.0.2.1\n      cmdb_alternate_addresses: [192.0.2.2]\n      ansible_password: PRIVATE_INVENTORY_SENTINEL\n    changed:\n      ansible_host: 192.0.2.3\n      cmdb_registration: dependency_only\n"), 0600)
	m := Manifest{Sources: []Source{{ID: "inventory", Path: inventory, Kind: "inventory", Project: "devops"}, {ID: "ledger", Path: md, Kind: "markdown", Project: "devops"}}}
	p, e := Build(m, filepath.Join(dir, "target.lbdb"))
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Conflicts) != 2 {
		t.Fatal(p.Conflicts)
	}
	if bytes.Contains(encoded(p), []byte("PRIVATE_INVENTORY_SENTINEL")) {
		t.Fatal("private inventory value retained")
	}
	m.HostAliases = map[string]string{"192.0.2.1": "host:merged", "192.0.2.2": "host:merged"}
	m.Reviews = []Review{{Key: "inventory:inventory:changed:registration", Decision: "prefer_ledger", Reason: "The CMDB ledger explicitly registers this host; inventory is a cross-reference."}}
	p, e = Build(m, filepath.Join(dir, "target.lbdb"))
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Conflicts) != 0 {
		t.Fatal(p.Conflicts)
	}
	if e = Verify(p, p.Target); e != nil {
		t.Fatal(e)
	}
	count := 0
	for _, item := range p.Candidate["entities"].([]any) {
		r := item.(map[string]any)
		if r["id"] == "host:merged" {
			count++
			if len(r["addresses"].([]any)) != 2 {
				t.Fatal(r)
			}
		}
	}
	if count != 1 {
		t.Fatal("explicit aliases were not merged")
	}
}

func TestHistoricalAndFencedRoutesAreReferencesAndUDPIsNotReused(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "cmdb.md")
	md := "# Ledger\n\n## Hosts\n\n|IP|主机名|\n|---|---|\n|192.0.2.1|A|\n\n## 历史\n- Caddy: `192.0.2.1:/etc/caddy/conf.d/old.test.conf` → `192.0.2.1:18000`\n\n## Caddy 配置 (192.0.2.1)\n```text\n- Caddy: `192.0.2.1:/etc/caddy/conf.d/example.test.conf` → `192.0.2.1:18000`\n```\n\n## 192.0.2.1 - UDP\n```yaml\nservices:\n  udp:\n    ports: [\"18000:80/udp\"]\n```\n\n## Caddy 配置 (192.0.2.1)\n- Caddy: `192.0.2.1:/etc/caddy/conf.d/current.test.conf` → `192.0.2.1:18000`\n"
	os.WriteFile(source, []byte(md), 0600)
	p, e := Build(Manifest{Sources: []Source{{ID: "ledger", Path: source, Kind: "markdown", Project: "devops"}}}, filepath.Join(dir, "target.lbdb"))
	if e != nil {
		t.Fatal(e)
	}
	entities := map[string]Record{}
	routes := 0
	for _, v := range p.Candidate["entities"].([]any) {
		r := v.(map[string]any)
		entities[str(r["id"])] = r
		if r["kind"] == "route" {
			routes++
			if r["name"] != "current.test → 192.0.2.1:18000" {
				t.Fatal("historical/example route became current", r)
			}
		}
	}
	if routes != 1 {
		t.Fatal(routes)
	}
	for _, v := range p.Candidate["relations"].([]any) {
		r := v.(map[string]any)
		if r["kind"] == "forwards_to" && entities[str(r["to_id"])]["protocol"] == "udp" {
			t.Fatal("TCP route reused a UDP endpoint")
		}
	}
}
