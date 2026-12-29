package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func queryFixture(t *testing.T) *App {
	t.Helper()
	a, _ := openTest(t)
	entity := func(id, kind, project string) record {
		op := createEntity(id, kind, id)
		r := obj(op["entity"])
		r["project"] = project
		r["environment"] = "test"
		return op
	}
	ops := []any{entity("host:proxy", "host", "infra"), entity("host:app", "host", "shared"), entity("host:foreign", "host", "other"), entity("service:proxy", "service", "infra"), entity("service:app", "service", "app"), entity("service:other", "service", "other"), entity("endpoint:app", "endpoint", "app"), entity("route:app", "route", "infra"), entity("resource:db", "resource", "app"), entity("service:orphan", "service", "app")}
	obj(ops[0].(record)["entity"])["name"] = "123"
	obj(ops[0].(record)["entity"])["attributes"] = record{"os": "macOS"}
	obj(ops[6].(record)["entity"])["port"] = 18080
	obj(ops[8].(record)["entity"])["attributes"] = record{"resource_type": "database", "provider": "local"}
	for _, edge := range []record{
		{"from_id": "service:proxy", "kind": "runs_on", "to_id": "host:proxy"},
		{"from_id": "service:app", "kind": "runs_on", "to_id": "host:app"},
		{"from_id": "service:other", "kind": "runs_on", "to_id": "host:app"},
		{"from_id": "service:app", "kind": "exposes", "to_id": "endpoint:app"},
		{"from_id": "endpoint:app", "kind": "bound_to", "to_id": "host:app"},
		{"from_id": "service:app", "kind": "uses", "to_id": "resource:db"},
		{"from_id": "route:app", "kind": "handled_by", "to_id": "service:proxy"},
		{"from_id": "route:app", "kind": "forwards_to", "to_id": "endpoint:app"},
	} {
		ops = append(ops, record{"op": "relation.create", "relation": edge})
	}
	callTest(t, a, "apply_changes", intent(a, "query-fixture", ops...))
	return a
}

func TestTypedQueriesNativeArraysAttributesAndCursors(t *testing.T) {
	a := queryFixture(t)
	q := record{"filters": []any{record{"field": "attributes.os", "op": "eq", "value": "macOS"}}}
	r := callTest(t, a, "list_entities", q)
	items := array(obj(r.Data)["items"])
	if len(items) != 1 || idOf(obj(items[0])) != "host:proxy" {
		t.Fatalf("registered attribute query: %+v", r)
	}
	for _, value := range []any{[]any{}, nil} {
		r = callTest(t, a, "list_entities", record{"filters": []any{record{"field": "tags", "op": "eq", "value": value}}})
		if value != nil && len(array(obj(r.Data)["items"])) != 10 {
			t.Fatalf("empty typed array equality: %+v", r)
		}
	}
	r = callTest(t, a, "list_entities", record{"filters": []any{record{"field": "port", "op": "eq", "value": "18080"}}})
	if len(array(obj(r.Data)["items"])) != 1 {
		t.Fatal("typed numeric parsing", r)
	}
	r = callTest(t, a, "list_entities", record{"filters": []any{record{"field": "name", "op": "eq", "value": "123"}}})
	if len(array(obj(r.Data)["items"])) != 1 {
		t.Fatal("numeric-looking string changed", r)
	}
	r = callTest(t, a, "list_entities", record{"limit": 2})
	cursor := text(obj(r.Data)["next_cursor"])
	if cursor == "" {
		t.Fatal("missing cursor")
	}
	page := callTest(t, a, "list_entities", record{"limit": 2, "cursor": cursor})
	first, second := array(obj(r.Data)["items"]), array(obj(page.Data)["items"])
	if idOf(obj(first[0])) == idOf(obj(second[0])) {
		t.Fatal("page repeated")
	}
	forged := a.Call(context.Background(), "list_entities", record{"limit": 2, "cursor": "x" + cursor}, editor)
	if forged.Error == nil || forged.Error.Code != "INVALID_INPUT" {
		t.Fatal("forged cursor", forged)
	}
	callTest(t, a, "create_entity", record{"entity": record{"id": "host:new", "kind": "host", "name": "new"}, "expected_generation": a.state.Meta["generation"], "request_id": "change-cursor"})
	stale := a.Call(context.Background(), "list_entities", record{"limit": 2, "cursor": cursor}, editor)
	if stale.Error == nil || stale.Error.Code != "CURSOR_STALE" {
		t.Fatal("stale cursor", stale)
	}
	invalid := a.Call(context.Background(), "list_entities", record{"filters": []any{record{"field": "name) DELETE e", "op": "eq", "value": "x"}}}, editor)
	if invalid.Error == nil || invalid.Error.Code != "INVALID_INPUT" {
		t.Fatal("unregistered field accepted", invalid)
	}
}

func TestBoundedGraphTopologyDirectionsAndPaths(t *testing.T) {
	a := queryFixture(t)
	for _, depth := range []int{1, 2} {
		r := callTest(t, a, "get_topology", record{"view": "deployment", "root_id": "host:app", "depth": depth})
		data := obj(r.Data)
		nodes, edges := array(data["nodes"]), array(data["edges"])
		if len(nodes) < 4 || len(edges) < 3 {
			t.Fatalf("host root cannot traverse incoming edges depth%d: %+v", depth, data)
		}
		for _, value := range edges {
			edge := obj(value)
			if text(edge["kind"]) == "runs_on" && !strings.HasPrefix(text(edge["from_id"]), "service:") {
				t.Fatal("original direction reversed", edge)
			}
		}
	}
	r := callTest(t, a, "get_graph", record{"mode": "neighbors", "entity_id": "host:app", "direction": "out", "depth": 1})
	if len(array(obj(r.Data)["edges"])) != 0 {
		t.Fatal("out traversal used incoming edges", r)
	}
	alias := callTest(t, a, "get_graph", record{"mode": "neighbors", "root_id": "host:app", "include_deprecated": false, "direction": "out", "depth": 1})
	if text(obj(alias.Data)["root_id"]) != "host:app" {
		t.Fatal("legacy graph root alias did not resolve")
	}
	for _, bad := range []record{
		{"mode": "neighbors", "entity_id": "host:app", "root_id": "host:proxy"},
		{"mode": "neighbors", "entity_id": "host:app", "include_deprecated": true},
	} {
		failure := a.Call(context.Background(), "get_graph", bad, editor)
		if failure.Error == nil || failure.Error.Code != "INVALID_INPUT" {
			t.Fatalf("ambiguous/historical graph was accepted: %+v", failure)
		}
	}
	r = callTest(t, a, "get_graph", record{"mode": "neighbors", "entity_id": "host:app", "direction": "both", "depth": 2, "limits": record{"max_nodes": 2, "max_edges": 1}})
	data := obj(r.Data)
	if !flag(data["truncated"]) || len(array(data["nodes"])) > 2 || len(array(data["edges"])) > 1 {
		t.Fatal("graph limits ignored", r)
	}
	r = callTest(t, a, "get_graph", record{"mode": "path", "from_id": "host:proxy", "to_id": "host:app", "direction": "both", "depth": 4})
	paths := array(obj(r.Data)["paths"])
	if len(paths) == 0 {
		t.Fatal("missing explicit proxy path", r)
	}
	for _, value := range paths {
		path := obj(value)
		if len(stringsOf(path["edge_ids"])) > 4 {
			t.Fatal("path exceeded depth")
		}
		for _, id := range stringsOf(path["edge_ids"]) {
			if a.state.Links[id] == nil {
				t.Fatal("invented edge in path", id)
			}
		}
	}
	invalid := a.Call(context.Background(), "get_graph", record{"mode": "path", "entity_id": "host:app", "from_id": "host:proxy", "to_id": "host:app"}, editor)
	if invalid.Error == nil || invalid.Error.Code != "INVALID_INPUT" {
		t.Fatal("mixed graph branch", invalid)
	}
}

func TestOverviewProjectionEvidenceFilteringTamperAndStaleness(t *testing.T) {
	a := queryFixture(t)
	r := callTest(t, a, "get_topology", record{"view": "overview"})
	data := obj(r.Data)
	aggregates := array(data["aggregate_edges"])
	if len(aggregates) < 2 {
		t.Fatal("missing evidence-based forwarding/resource aggregates", r)
	}
	var ref string
	for _, value := range aggregates {
		edge := obj(value)
		if text(edge["from_id"]) == "host:proxy" && text(edge["to_id"]) == "host:app" {
			ref = text(edge["projection_ref"])
		}
	}
	if ref == "" {
		t.Fatal("forwarding aggregate reference absent")
	}
	expanded := callTest(t, a, "get_topology", record{"view": "overview", "projection_ref": ref, "limit": 1})
	members := obj(expanded.Data)
	if len(array(members["paths"])) != 1 || len(array(members["edges"])) != 4 {
		t.Fatalf("aggregate lost real evidence: %+v", expanded)
	}
	for _, value := range array(members["edges"]) {
		edge := obj(value)
		if idOf(edge) == "" || a.state.Links[idOf(edge)] == nil {
			t.Fatal("aggregate invented a CRUD link")
		}
	}
	filtered := callTest(t, a, "get_topology", record{"view": "overview", "filters": record{"project": "app"}})
	selected := obj(filtered.Data)
	for _, value := range array(selected["nodes"]) {
		id := idOf(obj(value))
		if id == "host:foreign" || id == "host:proxy" {
			t.Fatal("project filter recursively leaked another project", filtered)
		}
	}
	for _, value := range array(selected["groups"]) {
		group := obj(value)
		if text(group["projection_ref"]) == "" {
			continue
		}
		groupMembers := callTest(t, a, "get_topology", record{"view": "overview", "projection_ref": group["projection_ref"]})
		for _, item := range array(obj(groupMembers.Data)["items"]) {
			if idOf(obj(item)) == "service:other" {
				t.Fatal("shared host pulled other project's service")
			}
		}
	}
	forged := a.Call(context.Background(), "get_topology", record{"view": "overview", "projection_ref": "x" + ref}, editor)
	if forged.Error == nil || forged.Error.Code != "INVALID_INPUT" {
		t.Fatal("tampered projection accepted", forged)
	}
	callTest(t, a, "update_entity", record{"id": "host:app", "patch": record{"name": "Changed"}, "if_revision": 1, "expected_generation": a.state.Meta["generation"], "request_id": "invalidate-view"})
	stale := a.Call(context.Background(), "get_topology", record{"view": "overview", "projection_ref": ref}, editor)
	if stale.Error == nil || stale.Error.Code != "VIEW_STALE" {
		t.Fatal("stale projection accepted", stale)
	}
}

func TestDirtyFTSSchemaRecipesAndPrincipalReceipt(t *testing.T) {
	a := queryFixture(t)
	schema := callTest(t, a, "get_schema", record{"section": "recipes"})
	if len(array(obj(schema.Data)["recipes"])) < 3 {
		t.Fatal("missing task recipes")
	}
	a.state.Meta["index_state"] = "dirty"
	r := a.Call(context.Background(), "search_entities", record{"query": "app"}, editor)
	if r.Error == nil || r.Error.Code != "INDEX_NOT_READY" {
		t.Fatal("dirty FTS read accepted", r)
	}
	callTest(t, a, "list_entities", record{"kind": "host"})
	a.state.Meta["index_state"] = "ready"
	reader := Principal{ID: "other-reader", Role: "reader", Transport: "local"}
	r = a.Call(context.Background(), "get_changes", record{"request_id": "query-fixture"}, reader)
	if r.Error == nil || r.Error.Code != "NOT_FOUND" {
		t.Fatal("receipt crossed principal boundary", r)
	}
	r = callTest(t, a, "get_changes", record{"request_id": "query-fixture"})
	if obj(r.Data)["response"] == nil {
		t.Fatal("missing committed receipt")
	}
}

func TestOverviewPagesUnplacedProjectsAndTheirMembers(t *testing.T) {
	a, _ := openTest(t)
	ops := []any{}
	for i := 0; i < 7; i++ {
		op := createEntity(fmt.Sprintf("service:unplaced-%d", i), "service", "Unplaced")
		obj(op["entity"])["project"] = fmt.Sprintf("project-%d", i)
		ops = append(ops, op)
	}
	callTest(t, a, "apply_changes", intent(a, "unplaced-projects", ops...))
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 4; page++ {
		input := record{"view": "overview", "limits": record{"max_nodes": 2}}
		if cursor != "" {
			input["cursor"] = cursor
		}
		r := callTest(t, a, "get_topology", input)
		data := obj(r.Data)
		groups := array(data["groups"])
		if len(groups) > 2 || len(array(data["nodes"])) != 0 {
			t.Fatalf("unplaced groups exceeded the view budget: %+v", data)
		}
		for _, value := range groups {
			group := obj(value)
			id := idOf(group)
			if seen[id] {
				t.Fatal("orphan group repeated across pages")
			}
			seen[id] = true
			members := callTest(t, a, "get_topology", record{"view": "overview", "projection_ref": group["projection_ref"]})
			if len(array(obj(members.Data)["items"])) != 1 {
				t.Fatal("unplaced group cannot expand its real asset")
			}
		}
		cursor = text(data["next_cursor"])
		if cursor == "" {
			break
		}
	}
	if len(seen) != 7 || cursor != "" {
		t.Fatalf("bounded pagination lost unplaced projects: %d", len(seen))
	}
}
