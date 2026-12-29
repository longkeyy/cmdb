package core

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
)

func IsWrite(action string, input map[string]any) bool {
	if action == "preview_changes" {
		return false
	}
	if flag(input["dry_run"]) && contains([]string{"create_entity", "update_entity", "delete_entity", "create_relation", "update_relation", "delete_relation", "apply_changes", "register_host", "move_service"}, action) {
		return false
	}
	return contains([]string{"create_entity", "update_entity", "delete_entity", "create_relation", "update_relation", "delete_relation", "apply_changes", "register_host", "move_service", "import_snapshot", "migration_apply", "reindex"}, action)
}
func (a *App) execute(ctx context.Context, action string, in record, p Principal) (out Response) {
	defer func() {
		if recovered := recover(); recovered != nil {
			switch e := recovered.(type) {
			case fault:
				out = a.failure(e.code, e.message, e.details)
			default:
				out = a.failure("STORAGE_ERROR", "Storage operation failed; inspect local diagnostics and run doctor", nil)
				fmt.Fprintf(os.Stderr, "cmdb storage failure: %v\n", e)
			}
		}
	}()
	require(p.ID != "" && contains([]string{"reader", "editor"}, p.Role), "FORBIDDEN", "A trusted principal is required")
	if IsWrite(action, in) {
		require(p.Role == "editor" && !a.options.ReadOnly, "FORBIDDEN", "This session is read-only")
	}
	switch action {
	case "create_entity", "update_entity", "delete_entity", "create_relation", "update_relation", "delete_relation", "apply_changes", "preview_changes", "register_host", "move_service":
		return a.mutate(action, in, p)
	case "get_schema":
		return a.success(a.schema(p, in))
	case "status":
		return a.success(a.meta())
	case "doctor":
		return a.success(record{"entity_count": len(a.state.Entities), "relation_count": len(a.state.Links), "change_count": len(a.state.Changes), "index_state": a.state.Meta["index_state"], "engine_version": "0.17.0", "source_registry": a.state.Meta["source_registry"]})
	case "get_entity":
		r := a.state.Entities[text(in["id"])]
		require(r != nil, "NOT_FOUND", "Entity not found; search or list to resolve its stable ID")
		return a.success(clone(r))
	case "get_relation":
		r := a.state.Links[text(in["id"])]
		require(r != nil, "NOT_FOUND", "Relation not found")
		return a.success(clone(r))
	case "list_entities", "list_relations", "search_entities":
		return a.list(action, in)
	case "get_graph":
		return a.graph(in)
	case "get_topology":
		return a.topology(in)
	case "inspect_host":
		return a.inspectHost(in)
	case "inspect_service":
		return a.inspectService(in)
	case "get_changes":
		return a.changes(in, p)
	case "reindex":
		require(p.Transport == "local", "FORBIDDEN", "Index maintenance is offline only")
		a.rebuildIndex()
		return a.success(a.meta())
	case "export_snapshot":
		require(p.Transport == "local", "FORBIDDEN", "Snapshot export is offline only")
		return a.success(a.snapshot())
	case "import_snapshot", "migration_apply":
		require(p.Transport == "local", "FORBIDDEN", "Import is offline only")
		return a.importSnapshot(action, in)
	default:
		fail("UNSUPPORTED_OPERATION", "Operation is not implemented or not exposed", record{"action": action})
	}
	return out
}
func (a *App) mutate(action string, in record, p Principal) Response {
	preview := action == "preview_changes" || flag(in["dry_run"])
	require(text(in["expected_generation"]) != "", "PRECONDITION_REQUIRED", "expected_generation is required; read schema/status first")
	require(text(in["expected_generation"]) == text(a.state.Meta["generation"]), "GENERATION_MISMATCH", "Database generation changed; reread records and construct a new intent")
	requestID := text(in["request_id"])
	if !preview {
		require(requestID != "" && len(requestID) <= 200, "PRECONDITION_REQUIRED", "A stable request_id is required for writes")
	}
	var operations []any
	task := action == "register_host" || action == "move_service"
	intent := record{"type": "mutation", "if_db_revision": in["if_db_revision"]}
	if task {
		args := clone(in)
		delete(args, "request_id")
		delete(args, "dry_run")
		intent = record{"type": action, "input": args}
	} else {
		operations = normalizeOperations(action, in)
		intent["operations"] = operations
	}
	intentHash := hash(intent)
	if !preview {
		for _, event := range a.state.Changes {
			if text(event["record_type"]) == "receipt" && text(event["request_id"]) == requestID && text(event["principal_id"]) == p.ID && text(event["generation"]) == text(a.state.Meta["generation"]) {
				require(text(event["intent_hash"]) == intentHash, "IDEMPOTENCY_CONFLICT", "request_id is already bound to a different intent")
				response := decodeResponse(event["response"])
				response.Meta = a.meta()
				response.Meta["committed"] = flag(event["committed"])
				response.Meta["replayed"] = true
				response.Meta["committed_revision"] = event["committed_revision"]
				response.Meta["request_id"] = requestID
				return response
			}
		}
	}
	if in["if_db_revision"] != nil {
		require(num(in["if_db_revision"]) == num(a.state.Meta["db_revision"]), "REVISION_CONFLICT", "Database revision changed", a.meta())
	}
	if task {
		if action == "register_host" {
			operations = a.registerOperations(in)
		} else {
			operations = a.moveOperations(in)
		}
	}
	require(len(operations) > 0 && len(operations) <= 50, "INVALID_INPUT", "A batch must contain 1 through 50 operations")
	candidate := clone(a.state)
	changedEntities := map[string]bool{}
	changedLinks := map[string]bool{}
	for _, value := range operations {
		op := obj(value)
		require(op != nil, "INVALID_INPUT", "Each operation must be an object")
		a.applyOperation(&candidate, op, changedEntities, changedLinks)
	}
	validateState(candidate)
	diffs := []any{}
	affected := []any{}
	stamp := now()
	finalize := func(table string, old, new map[string]record, ids map[string]bool) {
		for _, id := range sortedKeys(ids) {
			before, after := old[id], new[id]
			if js(before) == js(after) {
				continue
			}
			after["updated_at"] = stamp
			if before == nil {
				after["created_at"] = stamp
				after["revision"] = int64(1)
			} else {
				after["created_at"] = before["created_at"]
				after["revision"] = num(before["revision"]) + 1
			}
			diffs = append(diffs, record{"type": table, "id": id, "before": clone(before), "after": clone(after)})
			affected = append(affected, record{"type": table, "id": id, "revision": after["revision"]})
		}
	}
	finalize("entity", a.state.Entities, candidate.Entities, changedEntities)
	finalize("relation", a.state.Links, candidate.Links, changedLinks)
	if preview {
		return a.success(record{"operations": operations, "diff": diffs, "affected": affected, "if_db_revision": a.state.Meta["db_revision"], "expected_generation": a.state.Meta["generation"], "committed": false})
	}
	changed := len(diffs) > 0
	if changed {
		candidate.Meta["db_revision"] = num(candidate.Meta["db_revision"]) + 1
		candidate.Meta["index_state"] = "dirty"
	}
	response := a.success(record{"affected": affected, "diff": diffs, "request_id": requestID, "committed_revision": candidate.Meta["db_revision"]})
	response.Meta["committed"] = changed
	response.Meta["db_revision"] = candidate.Meta["db_revision"]
	response.Meta["index_state"] = candidate.Meta["index_state"]
	response.Meta["request_id"] = requestID
	response.Meta["committed_revision"] = candidate.Meta["db_revision"]
	receipt := record{"id": randomID(), "record_type": "receipt", "request_id": requestID, "principal_id": p.ID, "transport": p.Transport, "client_kind": p.ClientKind, "generation": candidate.Meta["generation"], "intent_hash": intentHash, "committed": changed, "committed_revision": candidate.Meta["db_revision"], "created_at": stamp, "response": response, "diff": diffs}
	candidate.Changes = append(candidate.Changes, receipt)
	a.persist(candidate, changedEntities, changedLinks, []record{receipt})
	if changed {
		func() {
			defer func() {
				if recover() != nil {
					response.OK = false
					response.Error = &Problem{Code: "INDEX_NOT_READY", Message: "Data committed; search index needs repair. Read records or run offline reindex before searching.", Stage: "post_commit"}
				}
			}()
			a.rebuildIndex()
		}()
	}
	response.Meta["index_state"] = a.state.Meta["index_state"]
	return response
}
func decodeResponse(v any) Response { return cloneResponse(v) }
func normalizeOperations(action string, in record) []any {
	if action == "apply_changes" || action == "preview_changes" {
		if in["schema_version"] != nil {
			require(num(in["schema_version"]) == 1, "INVALID_INPUT", "Unsupported operation schema version")
		}
		ops := array(in["operations"])
		require(ops != nil, "INVALID_INPUT", "operations must be an array")
		return clone(ops)
	}
	kind := "entity"
	if strings.Contains(action, "relation") {
		kind = "relation"
	}
	op := record{"if_revision": in["if_revision"]}
	switch {
	case strings.HasPrefix(action, "create_"):
		op["op"] = kind + ".create"
		r := obj(in[kind])
		if r == nil {
			r = pick(in, linkFields)
		}
		require(r != nil, "INVALID_INPUT", kind+" object is required")
		op[kind] = r
	case strings.HasPrefix(action, "update_"):
		op["op"] = kind + ".patch"
		op["id"] = in["id"]
		op["patch"] = in["patch"]
		if replacement := obj(in["replacement"]); replacement != nil {
			require(in["patch"] == nil, "INVALID_INPUT", "patch and replacement are mutually exclusive")
			op["op"] = "relation.replace"
			op["replacement"] = replacement
		}
	case strings.HasPrefix(action, "delete_"):
		op["op"] = kind + ".retire"
		op["id"] = in["id"]
	}
	return []any{op}
}
func (a *App) writable(r record) {
	if r == nil {
		return
	}
	sid := text(r["source_id"])
	registry := obj(a.state.Meta["source_registry"])
	source := obj(registry[sid])
	if text(source["state"]) == "shadow" {
		fail("SOURCE_READ_ONLY", "Maintain this source in its original ledger until its explicit cutover; rebuild the shadow candidate", record{"source_id": sid})
	}
}
func (a *App) applyOperation(s *state, op record, changedE, changedL map[string]bool) {
	name := text(op["op"])
	pieces := strings.Split(name, ".")
	require(len(pieces) == 2 && contains([]string{"entity", "relation"}, pieces[0]), "INVALID_INPUT", "Unknown mutation operation")
	link := pieces[0] == "relation"
	verb := pieces[1]
	table := s.Entities
	changed := changedE
	fields := entityFields
	if link {
		table = s.Links
		changed = changedL
		fields = linkFields
	}
	require(contains([]string{"create", "upsert", "patch", "retire", "replace"}, verb), "INVALID_INPUT", "Unknown mutation operation")
	var r record
	id := text(op["id"])
	if verb == "create" || verb == "upsert" {
		r = obj(op[pieces[0]])
		if r == nil {
			r = pick(op, fields)
		}
		r = clone(r)
		require(r != nil, "INVALID_INPUT", "Mutation record is required")
		for k := range r {
			require(contains(fields, k), "INVALID_INPUT", "Unrecognized or read-only record field", record{"field": k})
		}
		if link {
			delete(r, "id")
			r["id"] = relationID(r)
		}
		id = idOf(r)
	}
	before := table[id]
	a.writable(before)
	if verb == "create" {
		require(before == nil, "ALREADY_EXISTS", "Record identity already exists; read it before updating", record{"id": id})
	}
	if verb == "patch" || verb == "retire" || verb == "replace" {
		require(before != nil, "NOT_FOUND", "Record does not exist", record{"id": id})
	}
	if before != nil {
		require(op["if_revision"] != nil, "PRECONDITION_REQUIRED", "An object if_revision is required", record{"id": id, "revision": before["revision"]})
		require(num(op["if_revision"]) == num(before["revision"]), "REVISION_CONFLICT", "Object revision changed; reread before changing it", record{"id": id, "revision": before["revision"]})
	}
	if verb == "replace" {
		require(link, "INVALID_INPUT", "Only relations support replacement")
		a.replaceOperation(s, op, before, changedL)
		return
	}
	if before == nil {
		r["source_id"] = "native"
		defaults(r, link)
	} else {
		patch := obj(op["patch"])
		if verb == "upsert" {
			patch = r
		}
		r = clone(before)
		if verb == "retire" {
			patch = record{"status": "deprecated"}
		}
		require(patch != nil, "INVALID_INPUT", "patch must be an object")
		for k, v := range patch {
			if verb == "upsert" && (k == "id" || (link && contains([]string{"from_id", "to_id", "kind", "qualifier"}, k))) {
				require(reflect.DeepEqual(before[k], v) || text(before[k]) == text(v), "INVALID_INPUT", "Upsert cannot change identity")
				continue
			}
			require(contains(fields, k) && !contains(immutable, k) && (!link || !contains([]string{"from_id", "to_id", "kind", "qualifier"}, k)), "INVALID_INPUT", "Field is immutable or unknown; use relation replacement for identity", record{"field": k})
			r[k] = v
		}
		if text(before["status"]) == "deprecated" && text(r["status"]) == "active" {
			r["verification"] = "unverified"
			r["evidence"] = []any{}
			r["last_verified_at"] = nil
			if !link {
				r["runtime_state"] = "unknown"
			}
			for _, k := range []string{"verification", "evidence", "last_verified_at"} {
				if v, ok := patch[k]; ok {
					r[k] = v
				}
			}
		}
	}
	validateRecord(r, link)
	table[id] = r
	changed[id] = true
	if link {
		a.writable(s.Entities[text(r["from_id"])])
		a.writable(s.Entities[text(r["to_id"])])
	}
	if !link && text(r["status"]) == "deprecated" {
		for lid, edge := range s.Links {
			if active(edge) && (text(edge["from_id"]) == id || text(edge["to_id"]) == id) {
				a.writable(edge)
				edge["status"] = "deprecated"
				changedL[lid] = true
			}
		}
	}
}
func (a *App) replaceOperation(s *state, op, before record, changed map[string]bool) {
	require(active(before), "INVALID_INPUT", "Replacement requires an active source relation")
	replacement := obj(op["replacement"])
	require(replacement != nil, "INVALID_INPUT", "replacement must be an object")
	target := pick(before, []string{"from_id", "kind", "to_id", "qualifier"})
	for _, k := range []string{"from_id", "kind", "to_id", "qualifier"} {
		if v, ok := replacement[k]; ok {
			target[k] = v
		}
	}
	target["id"] = relationID(target)
	target["status"] = "active"
	target["source_id"] = "native"
	target["attributes"] = record{}
	target["verification"] = "unverified"
	target["evidence"] = []any{}
	target["last_verified_at"] = nil
	attrs := obj(before["attributes"])
	target["attributes"] = pick(attrs, []string{"description", "notes", "labels"})
	patch := obj(replacement["patch"])
	for k, v := range patch {
		require(contains([]string{"attributes", "evidence", "verification", "last_verified_at", "status"}, k), "INVALID_INPUT", "Replacement patch field is not allowed")
		target[k] = v
	}
	if idOf(target) == idOf(before) {
		if len(patch) > 0 {
			next := clone(before)
			for k, v := range patch {
				next[k] = v
			}
			validateRecord(next, true)
			s.Links[idOf(before)] = next
			changed[idOf(before)] = true
		}
		return
	}
	if existing := s.Links[idOf(target)]; existing != nil {
		a.writable(existing)
		require(!active(existing), "ALREADY_EXISTS", "Target relation is already active", record{"id": idOf(existing)})
		revision := replacement["target_if_revision"]
		if revision == nil {
			revision = op["target_if_revision"]
		}
		require(revision != nil, "PRECONDITION_REQUIRED", "Restoring target requires target_if_revision", record{"id": idOf(existing), "revision": existing["revision"]})
		require(num(revision) == num(existing["revision"]), "REVISION_CONFLICT", "Target relation revision changed")
		target["created_at"] = existing["created_at"]
		target["revision"] = existing["revision"]
	}
	a.writable(s.Entities[text(target["from_id"])])
	a.writable(s.Entities[text(target["to_id"])])
	require(text(target["status"]) == "active", "INVALID_INPUT", "Replacement target must be active")
	validateRecord(target, true)
	before["status"] = "deprecated"
	changed[idOf(before)] = true
	s.Links[idOf(target)] = target
	changed[idOf(target)] = true
}
func validateState(s state) {
	bound := map[string]int{}
	parents := map[string][]string{}
	identities := map[string]string{}
	for _, r := range s.Entities {
		if !active(r) {
			continue
		}
		attrs := obj(r["attributes"])
		if text(attrs["provider_id"]) != "" {
			identity := hash([]string{text(attrs["provider"]), text(attrs["account"]), text(attrs["region"]), text(attrs["provider_id"])})
			require(identities[identity] == "" || identities[identity] == idOf(r), "DUPLICATE_IDENTITY", "Provider identity is already assigned", record{"ids": []string{identities[identity], idOf(r)}})
			identities[identity] = idOf(r)
		}
	}
	for _, e := range s.Links {
		from, to := s.Entities[text(e["from_id"])], s.Entities[text(e["to_id"])]
		require(from != nil && to != nil, "INVALID_RELATION", "All relation endpoints must exist, including retired records", record{"id": idOf(e)})
		if !active(e) {
			continue
		}
		require(active(from) && active(to), "INVALID_RELATION", "Active relation endpoints must exist and be non-deprecated", record{"id": idOf(e)})
		f, t, k := text(from["kind"]), text(to["kind"]), text(e["kind"])
		valid := false
		switch k {
		case "runs_on":
			valid = contains([]string{"service", "resource"}, f) && t == "host"
		case "exposes":
			valid = (f == "service" || (f == "resource" && contains([]string{"managed_database", "model_deployment", "cloudfront_distribution", "cloudflare_worker"}, text(obj(from["attributes"])["resource_type"])))) && t == "endpoint"
		case "bound_to":
			valid = f == "endpoint" && t == "host"
			bound[idOf(from)]++
			require(bound[idOf(from)] <= 1, "INVALID_RELATION", "An endpoint has at most one active host binding")
		case "routed_by":
			valid = contains([]string{"domain", "endpoint"}, f) && t == "route"
		case "handled_by":
			valid = f == "route" && (t == "service" || (t == "resource" && contains([]string{"cloudfront_distribution", "cloudflare_worker", "nat_gateway"}, text(obj(to["attributes"])["resource_type"]))))
		case "forwards_to":
			valid = f == "route" && contains([]string{"endpoint", "domain"}, t)
		case "resolves_to":
			valid = f == "domain" && contains([]string{"host", "domain"}, t)
		case "depends_on", "feeds_into":
			valid = contains([]string{"service", "resource"}, f) && contains([]string{"service", "resource"}, t)
		case "uses":
			valid = f == "service" && t == "resource"
		case "belongs_to":
			valid = f == "resource" && t == "account"
		case "documented_by":
			valid = t == "document"
		case "part_of":
			valid = f == "resource" && t == "resource" && idOf(from) != idOf(to)
			parents[idOf(from)] = append(parents[idOf(from)], idOf(to))
		case "located_in":
			valid = contains([]string{"host", "resource"}, f) && t == "resource" && contains([]string{"vpc", "subnet", "region"}, text(obj(to["attributes"])["resource_type"]))
		}
		require(valid, "INVALID_RELATION", "Relationship type or endpoint kinds violate the schema", record{"relation_id": idOf(e), "kind": k})
	}
	visiting, done := map[string]bool{}, map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		require(!visiting[id], "INVALID_RELATION", "part_of cannot contain cycles")
		if done[id] {
			return
		}
		visiting[id] = true
		for _, parent := range parents[id] {
			visit(parent)
		}
		visiting[id] = false
		done[id] = true
	}
	for id := range parents {
		visit(id)
	}
}
func (a *App) persist(next state, entities, links map[string]bool, events []record) {
	a.query("BEGIN TRANSACTION", nil)
	committed := false
	defer func() {
		if !committed {
			func() { defer func() { _ = recover() }(); a.query("ROLLBACK", nil) }()
		}
	}()
	for _, id := range sortedKeys(entities) {
		r := next.Entities[id]
		params := record{"id": id, "record": js(r), "search": searchText(r)}
		for _, k := range []string{"kind", "name", "project", "environment", "owner", "scope", "status", "verification", "runtime_state", "port", "protocol", "uri", "revision"} {
			params[k] = r[k]
		}
		listAssignments := []string{}
		for _, k := range []string{"addresses", "tags", "aliases"} {
			values := stringsOf(r[k])
			if len(values) == 0 {
				listAssignments = append(listAssignments, "e."+k+"=CAST([] AS STRING[])")
			} else {
				params[k] = values
				listAssignments = append(listAssignments, "e."+k+"=$"+k)
			}
		}
		a.query("MERGE (e:Entity {id:$id}) SET e.kind=$kind,e.name=$name,e.project=$project,e.environment=$environment,e.owner=$owner,e.scope=$scope,e.status=$status,e.verification=$verification,e.runtime_state=$runtime_state,"+strings.Join(listAssignments, ",")+",e.port=$port,e.protocol=$protocol,e.uri=$uri,e.revision=$revision,e.record_json=$record,e.search_text=$search", params)
	}
	for _, id := range sortedKeys(links) {
		r := next.Links[id]
		existing := a.state.Links[id]
		params := record{"id": id, "from": r["from_id"], "to": r["to_id"], "kind": r["kind"], "qualifier": text(r["qualifier"]), "status": r["status"], "revision": r["revision"], "record": js(r)}
		if existing == nil {
			rows := a.query("MATCH (a:Entity {id:$from}),(b:Entity {id:$to}) CREATE (a)-[r:Link {id:$id,kind:$kind,qualifier:$qualifier,status:$status,revision:$revision,record_json:$record}]->(b) RETURN r.id AS id", params)
			require(len(rows) == 1, "STORAGE_ERROR", "Relation insert did not affect exactly one record")
		} else {
			rows := a.query("MATCH ()-[r:Link]->() WHERE r.id=$id SET r.status=$status,r.revision=$revision,r.record_json=$record RETURN r.id AS id", pick(params, []string{"id", "status", "revision", "record"}))
			require(len(rows) == 1, "STORAGE_ERROR", "Relation update did not affect exactly one record")
		}
	}
	for _, event := range events {
		a.query("CREATE (:Change {id:$id,record_json:$record})", record{"id": event["id"], "record": js(event)})
	}
	a.query("MERGE (m:Meta {id:'core'}) SET m.value=$value", record{"value": js(next.Meta)})
	a.query("COMMIT", nil)
	committed = true
	a.state = next
}
