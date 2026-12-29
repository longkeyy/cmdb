package core

import (
	"encoding/json"
	"reflect"
	"sort"
)

func cloneResponse(v any) Response { var r Response; _ = json.Unmarshal([]byte(js(v)), &r); return r }
func (a *App) snapshot() record {
	entities, links, changes := []any{}, []any{}, []any{}
	for _, id := range sortedKeys(a.state.Entities) {
		entities = append(entities, clone(a.state.Entities[id]))
	}
	for _, id := range sortedKeys(a.state.Links) {
		links = append(links, clone(a.state.Links[id]))
	}
	ordered := append([]record{}, a.state.Changes...)
	sort.Slice(ordered, func(i, j int) bool { return idOf(ordered[i]) < idOf(ordered[j]) })
	for _, c := range ordered {
		changes = append(changes, clone(c))
	}
	metadata := clone(a.state.Meta)
	delete(metadata, "projection_secret")
	payload := record{"entities": entities, "relations": links, "changes": changes, "metadata": metadata}
	payload["manifest"] = record{"schema_version": 1, "engine_version": "0.17.0", "instance_id": metadata["instance_id"], "generation": metadata["generation"], "entity_count": len(entities), "relation_count": len(links), "change_count": len(changes), "checksums": record{"entities": hash(entities), "relations": hash(links), "changes": hash(changes), "metadata": hash(metadata)}}
	return payload
}
func (a *App) importSnapshot(action string, in record) Response {
	migration := action == "migration_apply"
	var payload record
	if migration {
		payload = obj(in["candidate"])
	} else {
		payload = obj(in["snapshot"])
	}
	require(payload != nil, "INVALID_INPUT", "A complete snapshot or migration candidate is required")
	planHash := text(in["plan_hash"])
	if migration {
		require(len(planHash) == 64, "INVALID_INPUT", "A verified migration plan hash is required")
		if text(a.state.Meta["migration_plan_hash"]) == planHash {
			require(num(a.state.Meta["db_revision"]) == num(a.state.Meta["migration_revision"]), "REVISION_CONFLICT", "Candidate has changed since this plan was applied")
			return a.success(record{"already_applied": true, "plan_hash": planHash})
		}
	}
	require(len(a.state.Entities) == 0 && len(a.state.Links) == 0 && len(a.state.Changes) == 0 && num(a.state.Meta["db_revision"]) == 0, "TARGET_NOT_EMPTY", "Restore and migration require an explicitly created empty target")
	manifest := obj(payload["manifest"])
	metadata := obj(payload["metadata"])
	require(num(manifest["schema_version"]) == 1 && text(manifest["engine_version"]) == "0.17.0", "INCOMPATIBLE_SCHEMA", "Snapshot schema or engine version is incompatible")
	checksums := obj(manifest["checksums"])
	for _, k := range []string{"entities", "relations", "changes", "metadata"} {
		require(text(checksums[k]) == hash(payload[k]), "CHECKSUM_MISMATCH", "Snapshot content checksum does not match", record{"section": k})
	}
	require(num(manifest["entity_count"]) == int64(len(array(payload["entities"]))) && num(manifest["relation_count"]) == int64(len(array(payload["relations"]))) && num(manifest["change_count"]) == int64(len(array(payload["changes"]))), "CHECKSUM_MISMATCH", "Snapshot counts do not match")
	require(num(metadata["schema_version"]) == 1 && text(metadata["instance_id"]) != "" && text(metadata["instance_id"]) == text(manifest["instance_id"]), "INVALID_INPUT", "Snapshot metadata is incomplete")
	next := state{Entities: map[string]record{}, Links: map[string]record{}, Meta: clone(metadata), Changes: []record{}}
	for _, item := range array(payload["entities"]) {
		r := clone(obj(item))
		require(r != nil, "INVALID_INPUT", "Invalid snapshot entity")
		validateRecord(r, false)
		require(num(r["revision"]) > 0, "INVALID_INPUT", "Snapshot records require positive revisions")
		require(next.Entities[idOf(r)] == nil, "DUPLICATE_IDENTITY", "Duplicate snapshot entity")
		next.Entities[idOf(r)] = r
	}
	for _, item := range array(payload["relations"]) {
		r := clone(obj(item))
		require(r != nil, "INVALID_INPUT", "Invalid snapshot relation")
		validateRecord(r, true)
		require(idOf(r) == relationID(r) && num(r["revision"]) > 0, "INVALID_INPUT", "Invalid snapshot relation identity or revision")
		require(next.Links[idOf(r)] == nil, "DUPLICATE_IDENTITY", "Duplicate snapshot relation")
		next.Links[idOf(r)] = r
	}
	for _, item := range array(payload["changes"]) {
		r := clone(obj(item))
		require(r != nil && idOf(r) != "", "INVALID_INPUT", "Invalid snapshot change")
		guardSecrets(r)
		next.Changes = append(next.Changes, r)
	}
	validateState(next)
	if migration {
		for _, r := range next.Entities {
			require(text(r["source_id"]) != "native" && text(obj(obj(next.Meta["source_registry"])[text(r["source_id"])])["state"]) == "shadow", "INVALID_INPUT", "Migration records require a shadow source")
		}
		for _, r := range next.Links {
			require(text(obj(obj(next.Meta["source_registry"])[text(r["source_id"])])["state"]) == "shadow", "INVALID_INPUT", "Migration relations require a shadow source")
		}
		next.Meta["db_revision"] = 1
		next.Meta["migration_plan_hash"] = planHash
		next.Meta["migration_revision"] = 1
		next.Changes = append(next.Changes, record{"id": randomID(), "record_type": "migration", "plan_hash": planHash, "created_at": now(), "committed_revision": 1, "principal_id": "local-migration"})
	}
	next.Meta["generation"] = randomID()
	next.Meta["projection_secret"] = randomID() + randomID()
	next.Meta["index_state"] = "dirty"
	e, l := map[string]bool{}, map[string]bool{}
	for id := range next.Entities {
		e[id] = true
	}
	for id := range next.Links {
		l[id] = true
	}
	a.persist(next, e, l, next.Changes)
	out := a.success(record{"restored": !migration, "imported": migration, "entity_count": len(e), "relation_count": len(l), "plan_hash": planHash})
	out.Meta["committed"] = true
	func() {
		defer func() {
			if recover() != nil {
				out.OK = false
				out.Error = &Problem{Code: "INDEX_NOT_READY", Message: "Import committed; run offline reindex before searching", Stage: "post_commit"}
			}
		}()
		a.rebuildIndex()
	}()
	out.Meta["index_state"] = a.state.Meta["index_state"]
	return out
}

// BuildCandidateSnapshot is used only by the local migration planner. It applies
// the same record and graph validation as ordinary writes, without opening a DB.
func BuildCandidateSnapshot(entities, relations []map[string]any, registry map[string]any) (result map[string]any, err error) {
	defer func() {
		if p := recover(); p != nil {
			if f, ok := p.(fault); ok {
				err = &CandidateError{f.code, f.message}
			} else {
				err = &CandidateError{"INVALID_INPUT", "Invalid candidate"}
			}
		}
	}()
	s := state{Entities: map[string]record{}, Links: map[string]record{}, Meta: record{"schema_version": 1, "engine_version": "0.17.0", "instance_id": randomID(), "generation": randomID(), "db_revision": 0, "index_state": "dirty", "tokenizer_version": 1, "source_registry": clone(registry)}, Changes: []record{}}
	stamp := now()
	for _, input := range entities {
		r := clone(input)
		defaults(r, false)
		r["revision"] = 1
		r["created_at"] = stamp
		r["updated_at"] = stamp
		validateRecord(r, false)
		before := s.Entities[idOf(r)]
		require(before == nil || reflect.DeepEqual(before, r), "DUPLICATE_IDENTITY", "Candidate identity requires an explicit merge", record{"id": idOf(r)})
		s.Entities[idOf(r)] = r
	}
	for _, input := range relations {
		r := clone(input)
		r["id"] = relationID(r)
		defaults(r, true)
		r["revision"] = 1
		r["created_at"] = stamp
		r["updated_at"] = stamp
		validateRecord(r, true)
		require(s.Links[idOf(r)] == nil, "DUPLICATE_IDENTITY", "Duplicate candidate relation")
		s.Links[idOf(r)] = r
	}
	validateState(s)
	return (&App{state: s}).snapshot(), nil
}

type CandidateError struct{ Code, Message string }

func (e *CandidateError) Error() string { return e.Code + ": " + e.Message }
