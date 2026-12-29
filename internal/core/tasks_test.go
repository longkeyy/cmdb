package core

import (
	"context"
	"path/filepath"
	"testing"
)

var taskEditor = Principal{ID: "task-test-editor", Role: "editor", Transport: "local"}

func taskApp(t *testing.T) *App {
	t.Helper()
	a, err := Open(Options{Path: filepath.Join(t.TempDir(), "tasks.lbdb"), Create: true, BufferPoolBytes: 128 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func taskCall(t *testing.T, a *App, action string, in record) Response {
	t.Helper()
	r := a.Call(context.Background(), action, in, taskEditor)
	if !r.OK {
		t.Fatalf("%s failed: %+v", action, r.Error)
	}
	return r
}

func taskWrite(t *testing.T, a *App, action string, input record) Response {
	t.Helper()
	in := clone(input)
	status := taskCall(t, a, "status", nil)
	in["expected_generation"] = status.Meta["generation"]
	if in["request_id"] == nil {
		in["request_id"] = randomID()
	}
	return taskCall(t, a, action, in)
}

func taskEntity(id, kind string, extra record) record {
	r := record{"id": id, "kind": kind, "name": id, "status": "active"}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func taskEdge(from, kind, to string) record {
	return record{"from_id": from, "kind": kind, "to_id": to}
}

func taskSeed(t *testing.T, a *App, entities, relations []record) {
	t.Helper()
	ops := []any{}
	for _, e := range entities {
		ops = append(ops, record{"op": "entity.create", "entity": e})
	}
	for _, e := range relations {
		ops = append(ops, record{"op": "relation.create", "relation": e})
	}
	taskWrite(t, a, "apply_changes", record{"operations": ops})
}

func TestTaskRegisterDirectSSHIsAtomicAndReplayable(t *testing.T) {
	a := taskApp(t)
	in := record{"host": record{"id": "host:ssh", "name": "SSH example", "addresses": []any{"192.0.2.10"}, "scope": "network:test"}, "management_access": []any{record{"key": "admin", "protocol": "ssh", "transport": "tcp", "address": "192.0.2.10", "scope": "network:test", "port": 2222}}}
	status := taskCall(t, a, "status", nil)
	in["expected_generation"], in["dry_run"] = status.Meta["generation"], true
	preview := a.Call(context.Background(), "register_host", in, Principal{ID: "reader", Role: "reader", Transport: "local"})
	if !preview.OK || len(array(obj(preview.Data)["operations"])) != 6 || preview.Meta["committed"] != false {
		t.Fatalf("invalid registration preview: %+v", preview)
	}
	missing := a.Call(context.Background(), "get_entity", record{"id": "host:ssh"}, taskEditor)
	if missing.OK || missing.Error.Code != "NOT_FOUND" {
		t.Fatal("dry run wrote the host")
	}
	delete(in, "dry_run")
	in["request_id"] = "register-ssh-once"
	created := taskCall(t, a, "register_host", in)
	if len(array(obj(created.Data)["affected"])) != 6 {
		t.Fatalf("registration did not create all six records: %+v", created.Data)
	}
	replay := taskCall(t, a, "register_host", in)
	if replay.Meta["replayed"] != true || num(replay.Meta["db_revision"]) != num(created.Meta["db_revision"]) {
		t.Fatal("registration replay changed data")
	}
	inspected := obj(taskCall(t, a, "inspect_host", record{"address": "192.0.2.10", "scope": "network:test"}).Data)
	access := array(inspected["management_access"])
	if len(access) != 1 || num(obj(access[0])["port"]) != 2222 || text(obj(access[0])["protocol"]) != "ssh" || obj(access[0])["matches_selector_address"] != true {
		t.Fatalf("management selector lost metadata: %+v", access)
	}
	if len(array(inspected["deployed_services"])) != 1 || text(obj(access[0])["verification"]) != "unverified" {
		t.Fatal("registration inferred live verification")
	}
	bad := clone(in)
	bad["host"] = record{"id": "host:invalid", "name": "invalid"}
	bad["request_id"] = "invalid-registration"
	obj(array(bad["management_access"])[0])["port"] = 0
	failed := a.Call(context.Background(), "register_host", bad, taskEditor)
	if failed.OK || num(failed.Meta["db_revision"]) != num(created.Meta["db_revision"]) {
		t.Fatal("invalid registration partially committed")
	}
	if a.Call(context.Background(), "get_entity", record{"id": "host:invalid"}, taskEditor).OK {
		t.Fatal("failed registration left a host")
	}
}

func TestTaskHostIPSelectorRequiresScopeWhenAmbiguous(t *testing.T) {
	a := taskApp(t)
	taskSeed(t, a, []record{
		taskEntity("host:alpha", "host", record{"addresses": []any{"192.0.2.99"}, "scope": "network:alpha"}),
		taskEntity("host:beta", "host", record{"addresses": []any{"192.0.2.99"}, "scope": "network:beta"}),
	}, nil)
	r := a.Call(context.Background(), "inspect_host", record{"address": "192.0.2.99"}, taskEditor)
	if r.OK || r.Error.Code != "AMBIGUOUS_SELECTOR" || len(array(obj(r.Error.Details)["candidates"])) != 2 {
		t.Fatalf("ambiguous selector was guessed: %+v", r)
	}
	scoped := obj(taskCall(t, a, "inspect_host", record{"address": "192.0.2.99", "scope": "network:alpha"}).Data)
	if idOf(obj(scoped["host"])) != "host:alpha" {
		t.Fatal("scope did not resolve exact host")
	}
	r = a.Call(context.Background(), "inspect_host", record{"host_id": "host:alpha", "address": "192.0.2.99"}, taskEditor)
	if r.OK || r.Error.Code != "INVALID_INPUT" {
		t.Fatal("mutually exclusive selectors accepted")
	}
}

func TestTaskMoveBackRestoresOriginalRelationAndFlagsPlacement(t *testing.T) {
	a := taskApp(t)
	old := taskEdge("service:move", "runs_on", "host:move-a")
	taskSeed(t, a, []record{
		taskEntity("host:move-a", "host", record{}), taskEntity("host:move-b", "host", record{}), taskEntity("service:move", "service", record{}),
		taskEntity("endpoint:move", "endpoint", record{"addresses": []any{"192.0.2.20"}, "scope": "network:test", "port": 8080}),
	}, []record{old, taskEdge("service:move", "exposes", "endpoint:move"), taskEdge("endpoint:move", "bound_to", "host:move-a")})
	oldID := relationID(old)
	status := taskCall(t, a, "status", nil)
	move := record{"service_id": "service:move", "source_relation_id": oldID, "target_host_id": "host:move-b", "if_revision": 1, "expected_generation": status.Meta["generation"], "request_id": "move-a-b"}
	taskCall(t, a, "move_service", move)
	newID := relationID(taskEdge("service:move", "runs_on", "host:move-b"))
	inspected := obj(taskCall(t, a, "inspect_host", record{"host_id": "host:move-b"}).Data)
	if len(array(inspected["bound_endpoints"])) != 0 || len(array(inspected["placement_conflicted"])) != 1 {
		t.Fatal("move silently transferred endpoint binding")
	}
	service := obj(taskCall(t, a, "inspect_service", record{"service_id": "service:move"}).Data)
	if len(array(service["placement_conflicted"])) != 1 {
		t.Fatal("service summary hid binding conflict")
	}
	back := record{"service_id": "service:move", "source_relation_id": newID, "target_host_id": "host:move-a", "if_revision": 1, "expected_generation": status.Meta["generation"], "request_id": "move-b-a"}
	missing := a.Call(context.Background(), "move_service", back, taskEditor)
	if missing.OK || missing.Error.Code != "PRECONDITION_REQUIRED" {
		t.Fatal("retired target restored without its version")
	}
	still := obj(taskCall(t, a, "get_relation", record{"id": newID}).Data)
	if !active(still) {
		t.Fatal("failed reverse move retired the current source")
	}
	back["target_if_revision"] = 2
	taskCall(t, a, "move_service", back)
	restored := obj(taskCall(t, a, "get_relation", record{"id": oldID}).Data)
	if !active(restored) || num(restored["revision"]) != 3 || text(restored["verification"]) != "unverified" {
		t.Fatalf("original identity was not restored correctly: %+v", restored)
	}
	if replay := taskCall(t, a, "move_service", move); replay.Meta["replayed"] != true {
		t.Fatal("original move was not replayable after subsequent moves")
	}
}

func TestTaskMultipleDeploymentsDoNotDuplicateBoundEndpoints(t *testing.T) {
	a := taskApp(t)
	taskSeed(t, a, []record{
		taskEntity("host:multi-a", "host", record{"addresses": []any{"192.0.2.1", "192.0.2.2"}, "scope": "network:test"}), taskEntity("host:multi-b", "host", record{"addresses": []any{"192.0.2.3"}, "scope": "network:test"}), taskEntity("service:multi", "service", record{}),
		taskEntity("endpoint:multi-a", "endpoint", record{"addresses": []any{"192.0.2.2"}, "scope": "network:test", "port": 8081}), taskEntity("endpoint:multi-b", "endpoint", record{"addresses": []any{"192.0.2.3"}, "scope": "network:test", "port": 8082}), taskEntity("endpoint:unplaced", "endpoint", record{"port": 8083}),
	}, []record{
		taskEdge("service:multi", "runs_on", "host:multi-a"), taskEdge("service:multi", "runs_on", "host:multi-b"), taskEdge("service:multi", "exposes", "endpoint:multi-a"), taskEdge("service:multi", "exposes", "endpoint:multi-b"), taskEdge("service:multi", "exposes", "endpoint:unplaced"), taskEdge("endpoint:multi-a", "bound_to", "host:multi-a"), taskEdge("endpoint:multi-b", "bound_to", "host:multi-b"),
	})
	for _, selector := range []record{{"address": "192.0.2.1", "scope": "network:test"}, {"host_id": "host:multi-b"}} {
		data := obj(taskCall(t, a, "inspect_host", selector).Data)
		bound := array(data["bound_endpoints"])
		if len(bound) != 1 || len(array(data["placement_unknown"])) != 1 || len(array(data["placement_conflicted"])) != 0 {
			t.Fatalf("multi-host endpoints were mixed: %+v", data)
		}
		if selector["address"] != nil && (idOf(obj(bound[0])) != "endpoint:multi-a" || obj(bound[0])["matches_selector_address"] != false) {
			t.Fatal("host address selector incorrectly claimed every endpoint listened on it")
		}
		if selector["host_id"] != nil && (idOf(obj(bound[0])) != "endpoint:multi-b" || obj(bound[0])["matches_selector_address"] != nil) {
			t.Fatal("host-ID selector lost per-host binding semantics")
		}
		if len(array(obj(array(data["deployed_services"])[0])["bound_endpoints"])) != 1 {
			t.Fatal("deployed service summary mixed per-host endpoints")
		}
	}
}
