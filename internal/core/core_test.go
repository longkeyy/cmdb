package core

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

var editor = Principal{ID: "test-editor", Role: "editor", Transport: "local", ClientKind: "test"}

func openTest(t *testing.T) (*App, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.lbdb")
	a, e := Open(Options{Path: path, Create: true, BufferPoolBytes: 128 << 20})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { a.Close() })
	return a, path
}
func callTest(t *testing.T, a *App, action string, input record) Response {
	t.Helper()
	r := a.Call(context.Background(), action, input, editor)
	if !r.OK {
		t.Fatalf("%s: %#v", action, r)
	}
	return r
}
func intent(a *App, request string, ops ...any) record {
	return record{"expected_generation": a.state.Meta["generation"], "request_id": request, "operations": ops}
}
func createEntity(id, kind, name string) record {
	return record{"op": "entity.create", "entity": record{"id": id, "kind": kind, "name": name, "status": "active"}}
}
func TestTransactionsCASIdempotencyFTSAndRestore(t *testing.T) {
	a, path := openTest(t)
	operations := []any{createEntity("host:a", "host", "生产服务器"), createEntity("host:b", "host", "备用服务器"), createEntity("service:api", "service", "中文检索服务")}
	original := intent(a, "initial", operations...)
	first := callTest(t, a, "apply_changes", original)
	if !flag(first.Meta["committed"]) || num(first.Meta["db_revision"]) != 1 {
		t.Fatal(first)
	}
	noop := callTest(t, a, "update_entity", record{"expected_generation": a.state.Meta["generation"], "request_id": "same-value", "id": "service:api", "if_revision": 1, "patch": record{"name": "中文检索服务"}})
	if flag(noop.Meta["committed"]) || num(noop.Meta["db_revision"]) != 1 || num(a.state.Entities["service:api"]["revision"]) != 1 {
		t.Fatal("same-value patch changed revisions", noop)
	}
	search := callTest(t, a, "search_entities", record{"query": "中文"})
	if len(array(obj(search.Data)["items"])) != 1 {
		t.Fatalf("Chinese FTS result: %#v", search)
	}
	retry := callTest(t, a, "apply_changes", original)
	if !flag(retry.Meta["replayed"]) || num(retry.Meta["db_revision"]) != 1 {
		t.Fatal(retry)
	}
	changed := clone(original)
	changed["operations"] = []any{createEntity("host:c", "host", "third")}
	r := a.Call(context.Background(), "apply_changes", changed, editor)
	if r.Error == nil || r.Error.Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal(r)
	}
	bad := intent(a, "rollback", createEntity("host:c", "host", "third"), record{"op": "relation.create", "relation": record{"from_id": "host:c", "kind": "runs_on", "to_id": "host:a"}})
	r = a.Call(context.Background(), "apply_changes", bad, editor)
	if r.OK || num(r.Meta["db_revision"]) != 1 || a.state.Entities["host:c"] != nil {
		t.Fatal("batch did not roll back", r)
	}
	update := record{"expected_generation": a.state.Meta["generation"], "request_id": "rename", "id": "service:api", "if_revision": 1, "patch": record{"name": "图谱维护"}}
	callTest(t, a, "update_entity", update)
	search = callTest(t, a, "search_entities", record{"query": "中文"})
	if len(array(obj(search.Data)["items"])) != 0 {
		t.Fatal("stale search after rename", search)
	}
	search = callTest(t, a, "search_entities", record{"query": "图谱"})
	if len(array(obj(search.Data)["items"])) != 1 {
		t.Fatal("missing search after rename", search)
	}
	update["request_id"] = "stale"
	r = a.Call(context.Background(), "update_entity", update, editor)
	if r.Error == nil || r.Error.Code != "REVISION_CONFLICT" {
		t.Fatal(r)
	}
	snapshot := callTest(t, a, "export_snapshot", nil)
	generation := a.state.Meta["generation"]
	instance := a.state.Meta["instance_id"]
	a.Close()
	reopened, e := Open(Options{Path: path, BufferPoolBytes: 128 << 20})
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	retry = callTest(t, reopened, "apply_changes", original)
	if !flag(retry.Meta["replayed"]) {
		t.Fatal("receipt lost after reopen", retry)
	}
	target, e := Open(Options{Path: filepath.Join(t.TempDir(), "restored.lbdb"), Create: true, BufferPoolBytes: 128 << 20})
	if e != nil {
		t.Fatal(e)
	}
	defer target.Close()
	restore := callTest(t, target, "import_snapshot", record{"snapshot": snapshot.Data})
	if !flag(restore.Meta["committed"]) || target.state.Meta["instance_id"] != instance || target.state.Meta["generation"] == generation {
		t.Fatal(restore)
	}
	r = target.Call(context.Background(), "apply_changes", original, editor)
	if r.Error == nil || r.Error.Code != "GENERATION_MISMATCH" {
		t.Fatal("old drafts accepted after restore", r)
	}
}
func TestOwnerLockCascadeRestoreAndReadOnlySource(t *testing.T) {
	a, path := openTest(t)
	_, e := Open(Options{Path: path, LockTimeout: time.Millisecond})
	if e == nil {
		t.Fatal("second DB owner accepted")
	}
	callTest(t, a, "apply_changes", intent(a, "graph", createEntity("host:a", "host", "A"), createEntity("service:a", "service", "service"), record{"op": "relation.create", "relation": record{"from_id": "service:a", "kind": "runs_on", "to_id": "host:a"}}))
	var edge record
	for _, r := range a.state.Links {
		edge = r
	}
	callTest(t, a, "delete_entity", record{"expected_generation": a.state.Meta["generation"], "request_id": "retire", "id": "host:a", "if_revision": 1})
	if active(a.state.Links[idOf(edge)]) || num(a.state.Links[idOf(edge)]["revision"]) != 2 {
		t.Fatal("incident edge not atomically retired")
	}
	callTest(t, a, "update_entity", record{"expected_generation": a.state.Meta["generation"], "request_id": "restore", "id": "host:a", "if_revision": 2, "patch": record{"status": "active"}})
	if active(a.state.Links[idOf(edge)]) {
		t.Fatal("restoring host reactivated historical edge")
	}
	callTest(t, a, "apply_changes", intent(a, "upsert", record{"op": "entity.upsert", "if_revision": 3, "entity": record{"id": "host:a", "kind": "host", "name": "A revised"}}))
	a.state.Entities["host:a"]["source_id"] = "ledger"
	a.state.Meta["source_registry"] = record{"ledger": record{"state": "shadow"}}
	denied := a.Call(context.Background(), "delete_entity", record{"expected_generation": a.state.Meta["generation"], "request_id": "shadow", "id": "host:a", "if_revision": 4}, editor)
	if denied.Error == nil || denied.Error.Code != "SOURCE_READ_ONLY" || flag(denied.Meta["committed"]) {
		t.Fatal(denied)
	}
}
func TestSensitiveAndInvalidInputsNeverCommit(t *testing.T) {
	a, _ := openTest(t)
	for _, attributes := range []record{{"password": "REDACTED"}, {"description": "https://user:pass@example.test"}, {"notes": "-----BEGIN PRIVATE KEY-----"}} {
		op := createEntity("host:bad", "host", "Bad")
		op["entity"].(record)["attributes"] = attributes
		r := a.Call(context.Background(), "apply_changes", intent(a, randomID(), op), editor)
		if r.OK || flag(r.Meta["committed"]) || len(a.state.Entities) != 0 {
			t.Fatal(r)
		}
	}
	fractional := createEntity("endpoint:fraction", "endpoint", "fractional")
	fractional["entity"].(record)["port"] = 22.5
	if a.Call(context.Background(), "apply_changes", intent(a, "fractional", fractional), editor).OK {
		t.Fatal("fractional port accepted")
	}
	retiredDangling := record{"op": "relation.create", "relation": record{"from_id": "missing:a", "to_id": "missing:b", "kind": "depends_on", "status": "deprecated"}}
	if a.Call(context.Background(), "apply_changes", intent(a, "dangling", retiredDangling), editor).OK {
		t.Fatal("retired dangling edge accepted")
	}
	reader := Principal{ID: "test-reader", Role: "reader", Transport: "local"}
	if a.Call(context.Background(), "reindex", record{"dry_run": true}, reader).OK {
		t.Fatal("dry_run bypassed maintenance role")
	}
}
