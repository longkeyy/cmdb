package core

var relationKinds = []string{"runs_on", "exposes", "bound_to", "routed_by", "handled_by", "forwards_to", "resolves_to", "depends_on", "feeds_into", "uses", "belongs_to", "documented_by", "part_of", "located_in"}

func (a *App) schema(p Principal, in record) record {
	section := text(in["section"])
	if section == "" {
		section = "all"
	}
	require(contains([]string{"all", "entities", "relations", "operations", "recipes", "capabilities"}, section), "INVALID_INPUT", "Unknown schema section")
	entity := record{"kinds": kinds, "fields": entityFields, "read_only": append(append([]string{}, immutable...), "created_at", "updated_at"), "attribute_fields": attributeFields, "resource_types": resourceTypes, "statuses": []string{"active", "stopped", "unknown", "deprecated"}, "verification": []string{"documented", "verified", "unverified", "conflicted"}, "evidence": "Structured source references only; raw paragraphs, passwords, tokens and credential-bearing URLs are rejected.", "patch_semantics": "Absent preserves; null clears nullable fields; arrays replace. Strict create never overwrites. Restore of an entity does not restore its old relations."}
	entity["create_schema"] = InputRecordSchema(false, false)
	entity["patch_schema"] = InputRecordSchema(false, true)
	relations := []any{
		record{"kind": "runs_on", "from": []string{"service", "resource"}, "to": []string{"host"}, "meaning": "Recorded deployment placement, not an observation of running health"},
		record{"kind": "exposes", "from": []string{"service", "resource"}, "to": []string{"endpoint"}, "constraint": "resource limited to managed_database/model_deployment/cloudfront_distribution/cloudflare_worker"},
		record{"kind": "bound_to", "from": []string{"endpoint"}, "to": []string{"host"}, "constraint": "At most one active host binding per endpoint"},
		record{"kind": "routed_by", "from": []string{"domain", "endpoint"}, "to": []string{"route"}},
		record{"kind": "handled_by", "from": []string{"route"}, "to": []string{"service", "resource"}, "constraint": "resource limited to registered forwarding resources"},
		record{"kind": "forwards_to", "from": []string{"route"}, "to": []string{"endpoint", "domain"}},
		record{"kind": "resolves_to", "from": []string{"domain"}, "to": []string{"host", "domain"}},
		record{"kind": "depends_on", "from": []string{"service", "resource"}, "to": []string{"service", "resource"}},
		record{"kind": "feeds_into", "from": []string{"service", "resource"}, "to": []string{"service", "resource"}, "meaning": "Recorded data flow, not automatic impact propagation"},
		record{"kind": "uses", "from": []string{"service"}, "to": []string{"resource"}},
		record{"kind": "belongs_to", "from": []string{"resource"}, "to": []string{"account"}},
		record{"kind": "documented_by", "from": kinds, "to": []string{"document"}},
		record{"kind": "part_of", "from": []string{"resource"}, "to": []string{"resource"}, "constraint": "Acyclic and no self relation"},
		record{"kind": "located_in", "from": []string{"host", "resource"}, "to": []string{"resource"}, "constraint": "Target resource_type=vpc/subnet/region; no reachability implied"},
	}
	operations := record{"types": []string{"entity.create", "entity.upsert", "entity.patch", "entity.retire", "relation.create", "relation.upsert", "relation.patch", "relation.replace", "relation.retire"}, "max_operations": 50, "metadata": record{"expected_generation": "Required observed generation for every business write or preview", "request_id": "Required stable caller key for actual writes; reuse identical request after OUTCOME_UNKNOWN", "if_revision": "Required object revision for update/retire/replace and upsert of an existing object", "if_db_revision": "Optional database-wide precondition; cannot replace object versions"}, "relation_identity": []string{"from_id", "kind", "to_id", "qualifier"}, "replacement": "patch or replacement, never both. A retired target requires target_if_revision. Location evidence resets on replacement/restore."}
	capabilities := record{"protocol_version": 1, "engine": "LadybugDB", "engine_version": a.state.Meta["engine_version"], "platform": "macOS", "roles": []string{"reader", "editor"}, "role": p.Role, "write_allowed": p.Role == "editor" && !a.options.ReadOnly, "search": "native FTS over normalized names/identifiers and Chinese unigram/bigram tokens; exact technical identifiers are prioritized", "graph_modes": []string{"neighbors", "path"}, "topology_views": []string{"overview", "deployment", "traffic"}, "physical_topology": false, "live_discovery": false, "arbitrary_query": false, "limits": record{"list_default": 20, "list_max": 200, "graph_depth_default": 2, "graph_depth_max": 5, "nodes_default": 100, "nodes_max": 200, "edges_default": 200, "edges_max": 400, "paths_default": 20, "paths_max": 50, "overview_nodes_default": 50, "overview_nodes_max": 120, "overview_edges_default": 100, "overview_edges_max": 240}}
	all := record{"schema_version": 1, "entities": entity, "relations": record{"kinds": relationKinds, "fields": linkFields, "constraints": relations}, "operations": operations, "capabilities": capabilities, "recipes": recipes()}
	obj(all["relations"])["create_schema"] = InputRecordSchema(true, false)
	obj(all["relations"])["patch_schema"] = InputRecordSchema(true, true)
	if section == "all" {
		return all
	}
	return record{"schema_version": 1, "section": section, section: all[section]}
}

// InputRecordSchema exposes the same registered fields to MCP and schema users.
// Cross-record constraints and patch three-state semantics remain in the executor.
func InputRecordSchema(link, patch bool) map[string]any {
	fields := entityFields
	if link {
		fields = linkFields
	}
	properties := record{}
	for _, field := range fields {
		if field == "id" && (patch || link) {
			continue
		}
		if link && patch && contains([]string{"from_id", "to_id", "kind", "qualifier"}, field) {
			continue
		}
		property := record{"type": []string{"string", "null"}}
		switch field {
		case "id":
			property = record{"type": "string", "minLength": 1, "maxLength": 256, "pattern": "^[^/\x00-\x1f]+$", "description": "Stable ID, never derived implicitly from a mutable address or name"}
		case "kind":
			choices := kinds
			if link {
				choices = relationKinds
			}
			property = record{"type": "string", "enum": choices}
		case "name":
			property = record{"type": "string", "minLength": 1, "description": "Display name; not a unique identity"}
		case "from_id", "to_id":
			property = record{"type": "string", "minLength": 1, "description": "Exact existing non-retired entity ID"}
		case "status":
			values := []string{"active", "stopped", "unknown", "deprecated"}
			if link {
				values = []string{"active", "deprecated"}
			}
			property = record{"type": "string", "enum": values, "description": "deprecated retires; explicit active on retired record restores only that record"}
		case "verification":
			property = record{"type": "string", "enum": []string{"documented", "verified", "unverified", "conflicted"}, "description": "verified requires explicit scoped evidence and last_verified_at"}
		case "aliases", "tags", "addresses":
			property = record{"type": []string{"array", "null"}, "items": record{"type": "string"}, "description": "Absent preserves; null clears; a provided array replaces the whole array"}
		case "port":
			property = record{"type": []string{"integer", "null"}, "minimum": 1, "maximum": 65535}
		case "attributes":
			attrs := record{}
			for _, key := range attributeFields {
				attrs[key] = record{}
			}
			attrs["resource_type"] = record{"type": "string", "enum": resourceTypes}
			attrs["secret_ref"] = record{"type": "string", "description": "External reference only; never a password/token/private key"}
			property = record{"type": []string{"object", "null"}, "properties": attrs, "additionalProperties": false, "description": "Only registered non-secret attributes. This object replaces the previous attributes object."}
		case "evidence":
			ref := record{}
			for _, key := range []string{"path", "heading", "file_sha256", "field", "recorded_at", "verification_scope", "source_id", "uri"} {
				ref[key] = record{"type": "string"}
			}
			for _, key := range []string{"line_start", "line_end"} {
				ref[key] = record{"type": "integer", "minimum": 1}
			}
			property = record{"type": []string{"array", "null"}, "maxItems": 100, "items": record{"type": "object", "properties": ref, "additionalProperties": false}, "description": "Structured source references only. Do not copy original document paragraphs or secret-bearing values."}
		}
		properties[field] = property
	}
	s := record{"type": "object", "properties": properties, "additionalProperties": false}
	if !patch {
		if link {
			s["required"] = []string{"from_id", "kind", "to_id"}
		} else {
			s["required"] = []string{"id", "kind", "name"}
		}
	}
	return s
}

func recipes() []any {
	return []any{
		record{"task": "查看一个IP上的服务", "tool": "cmdb_inspect_host", "input": record{"address": "192.0.2.10", "scope": "network:example-lab"}, "meaning": "Locate exact recorded host, then show all recorded deployments and separately show endpoints matching the selector address. Not a port scan.", "ambiguity": "Multiple hosts return candidates. Retry using an explicit host_id; never guess."},
		record{"task": "登记服务器及SSH端口", "tool": "cmdb_register_host", "input": record{"host": record{"id": "host:lab-example", "name": "示例服务器", "addresses": []string{"192.0.2.10"}, "scope": "network:example-lab", "status": "active"}, "management_access": []any{record{"key": "ssh-admin", "protocol": "ssh", "transport": "tcp", "address": "192.0.2.10", "scope": "network:example-lab", "port": 22}}, "expected_generation": "COPY_OBSERVED_GENERATION", "request_id": "CALLER_STABLE_REQUEST_ID", "dry_run": true}, "meaning": "One atomic registration with a service, endpoint and runs_on/exposes/bound_to per management access. No connection or deployment commands."},
		record{"task": "打开资产总览", "tool": "cmdb_get_topology", "input": record{"view": "overview"}, "meaning": "Bounded host/resource groups and real evidence-derived aggregates. View groups are not writable assets."},
		record{"task": "查看主机部署拓扑", "tool": "cmdb_get_topology", "input": record{"view": "deployment", "root_id": "host:lab-example", "depth": 2}, "meaning": "Traverse recorded deployment and binding edges in both directions; original edge direction is preserved."},
		record{"task": "查看域名访问链路", "tool": "cmdb_get_topology", "input": record{"view": "traffic", "root_id": "domain:app.example.com", "depth": 3}, "meaning": "Show recorded forwarding paths, not verified live network reachability."},
		record{"task": "修改已有资产", "tool": "cmdb_update_entity", "input": record{"id": "service:example", "patch": record{"tags": []string{"internal"}}, "if_revision": 7, "expected_generation": "COPY_OBSERVED_GENERATION", "request_id": "CALLER_STABLE_REQUEST_ID"}, "meaning": "First get the exact record. A version/generation conflict requires rereading and constructing a new intent."},
	}
}
