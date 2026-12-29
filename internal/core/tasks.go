package core

import (
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

var accessKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// registerOperations expands a record-only management workflow. It never probes
// listeners or reads credentials; its output goes through the normal executor.
func (a *App) registerOperations(in record) []any {
	host := clone(obj(in["host"]))
	require(host != nil, "INVALID_INPUT", "host must be a new entity object")
	require(host["kind"] == nil || text(host["kind"]) == "host", "INVALID_INPUT", "host.kind is fixed to host")
	host["kind"] = "host"
	for _, field := range []string{"revision", "created_at", "updated_at", "source_id"} {
		_, exists := host[field]
		require(!exists, "INVALID_INPUT", "New host contains a read-only field", record{"field": field})
	}
	defaults(host, false)
	validateRecord(host, false)
	accesses := array(in["management_access"])
	require(accesses != nil && len(accesses) <= 4, "INVALID_INPUT", "management_access must contain at most four direct listeners")
	operations := []any{record{"op": "entity.create", "entity": host}}
	keys := map[string]bool{}
	for _, value := range accesses {
		access := obj(value)
		require(access != nil, "INVALID_INPUT", "A management listener must be an object")
		for key := range access {
			require(contains([]string{"key", "protocol", "transport", "address", "scope", "port"}, key), "INVALID_INPUT", "Management listener field is not registered", record{"field": key})
		}
		key, protocol := text(access["key"]), text(access["protocol"])
		require(accessKeyPattern.MatchString(key) && !keys[key], "INVALID_INPUT", "Each management listener needs a unique stable key")
		keys[key] = true
		require(contains([]string{"ssh", "rdp", "winrm"}, protocol), "INVALID_INPUT", "Management protocol must be ssh, rdp or winrm")
		require(text(access["transport"]) == "tcp", "INVALID_INPUT", "Direct management listeners currently require transport=tcp")
		address, err := netip.ParseAddr(text(access["address"]))
		require(err == nil && !address.IsUnspecified(), "INVALID_INPUT", "Management address must be an explicit listener IP")
		require(strings.TrimSpace(text(access["scope"])) != "", "INVALID_INPUT", "Management scope must be explicit")
		port := num(access["port"])
		require(port >= 1 && port <= 65535, "INVALID_INPUT", "Management port must be explicitly between 1 and 65535")
		if v, ok := access["port"].(float64); ok {
			require(v == float64(port), "INVALID_INPUT", "Management port must be an integer")
		}
		base := strings.TrimPrefix(idOf(host), "host:") + ":management:" + key
		serviceID, endpointID := "service:"+base, "endpoint:"+base
		service := pick(host, []string{"project", "environment", "owner"})
		service["id"], service["kind"] = serviceID, "service"
		service["name"] = text(host["name"]) + " / " + strings.ToUpper(protocol) + " / " + key
		service["status"], service["runtime_state"], service["verification"] = "unknown", "unknown", "unverified"
		service["scope"] = access["scope"]
		service["attributes"] = record{"purpose": "management", "transport": "tcp"}
		endpoint := pick(host, []string{"project", "environment", "owner"})
		endpoint["id"], endpoint["kind"] = endpointID, "endpoint"
		endpoint["name"] = text(host["name"]) + " / " + strings.ToUpper(protocol) + " listener / " + key
		endpoint["addresses"], endpoint["scope"] = []any{address.String()}, access["scope"]
		endpoint["port"], endpoint["protocol"] = port, protocol
		endpoint["status"], endpoint["runtime_state"], endpoint["verification"] = "unknown", "unknown", "unverified"
		endpoint["attributes"] = record{"purpose": "management", "transport": "tcp"}
		operations = append(operations, record{"op": "entity.create", "entity": service}, record{"op": "entity.create", "entity": endpoint})
		for _, edge := range []record{
			{"from_id": serviceID, "kind": "runs_on", "to_id": idOf(host)},
			{"from_id": serviceID, "kind": "exposes", "to_id": endpointID},
			{"from_id": endpointID, "kind": "bound_to", "to_id": idOf(host)},
		} {
			operations = append(operations, record{"op": "relation.create", "relation": edge})
		}
	}
	require(len(operations) <= 50, "INVALID_INPUT", "Expanded host registration exceeds the batch budget")
	return operations
}

func (a *App) moveOperations(in record) []any {
	serviceID, sourceID, targetID := text(in["service_id"]), text(in["source_relation_id"]), text(in["target_host_id"])
	require(serviceID != "" && sourceID != "" && targetID != "", "INVALID_INPUT", "service_id, source_relation_id and target_host_id are required")
	service, source, target := a.state.Entities[serviceID], a.state.Links[sourceID], a.state.Entities[targetID]
	require(active(service) && text(service["kind"]) == "service", "INVALID_INPUT", "service_id must identify a non-deprecated service")
	require(active(target) && text(target["kind"]) == "host", "INVALID_INPUT", "target_host_id must identify a non-deprecated host")
	require(active(source) && text(source["kind"]) == "runs_on" && text(source["from_id"]) == serviceID, "INVALID_INPUT", "source_relation_id must identify this service's explicit active runs_on")
	require(in["if_revision"] != nil, "PRECONDITION_REQUIRED", "The old deployment relation's if_revision is required")
	require(num(in["if_revision"]) == num(source["revision"]), "REVISION_CONFLICT", "The source deployment relation changed", record{"id": sourceID, "revision": source["revision"]})
	a.writable(service)
	a.writable(source)
	a.writable(target)
	replacement := record{"from_id": serviceID, "kind": "runs_on", "to_id": targetID, "qualifier": text(source["qualifier"])}
	if v, exists := in["target_if_revision"]; exists {
		replacement["target_if_revision"] = v
	}
	return []any{record{"op": "relation.replace", "id": sourceID, "if_revision": in["if_revision"], "replacement": replacement}}
}

func addressMatches(addresses any, wanted netip.Addr) bool {
	for _, raw := range stringsOf(addresses) {
		if address, err := netip.ParseAddr(raw); err == nil && address.Unmap() == wanted.Unmap() {
			return true
		}
	}
	return false
}

func (a *App) activeTaskLinks() []record {
	edges := []record{}
	for _, id := range sortedKeys(a.state.Links) {
		e := a.state.Links[id]
		if active(e) && active(a.state.Entities[text(e["from_id"])]) && active(a.state.Entities[text(e["to_id"])]) {
			edges = append(edges, e)
		}
	}
	return edges
}

func (a *App) inspectHost(in record) Response {
	hostID, rawAddress := text(in["host_id"]), text(in["address"])
	require((hostID != "") != (rawAddress != ""), "INVALID_INPUT", "Provide exactly one of host_id or a precise address")
	require(rawAddress != "" || in["scope"] == nil, "INVALID_INPUT", "scope is only valid with an address selector")
	var selectorAddress netip.Addr
	scope, hasScope := text(in["scope"]), in["scope"] != nil
	if rawAddress != "" {
		var err error
		selectorAddress, err = netip.ParseAddr(rawAddress)
		require(err == nil, "INVALID_INPUT", "address must be a precise IPv4 or IPv6, not a name or CIDR")
		require(!hasScope || scope != "", "INVALID_INPUT", "A supplied scope must be nonempty")
	}
	edges := a.activeTaskLinks()
	bindings, exposures, deployments := map[string][]record{}, map[string][]record{}, map[string][]record{}
	serviceExposures := map[string][]record{}
	serviceHosts := map[string]map[string]bool{}
	for _, e := range edges {
		from, to := text(e["from_id"]), text(e["to_id"])
		switch text(e["kind"]) {
		case "bound_to":
			bindings[from] = append(bindings[from], e)
		case "exposes":
			exposures[to] = append(exposures[to], e)
			serviceExposures[from] = append(serviceExposures[from], e)
		case "runs_on":
			if text(a.state.Entities[from]["kind"]) == "service" {
				deployments[from] = append(deployments[from], e)
				if serviceHosts[from] == nil {
					serviceHosts[from] = map[string]bool{}
				}
				serviceHosts[from][to] = true
			}
		}
	}
	candidates := map[string]record{}
	if hostID != "" {
		h := a.state.Entities[hostID]
		require(active(h) && text(h["kind"]) == "host", "NOT_FOUND", "host_id must identify a non-deprecated host")
		candidates[hostID] = h
	} else {
		for _, id := range sortedKeys(a.state.Entities) {
			r := a.state.Entities[id]
			if !active(r) || (hasScope && text(r["scope"]) != scope) || !addressMatches(r["addresses"], selectorAddress) {
				continue
			}
			if text(r["kind"]) == "host" {
				candidates[id] = r
			}
			if text(r["kind"]) == "endpoint" {
				for _, e := range bindings[id] {
					h := a.state.Entities[text(e["to_id"])]
					if active(h) && text(h["kind"]) == "host" {
						candidates[idOf(h)] = h
					}
				}
			}
		}
	}
	require(len(candidates) > 0, "NOT_FOUND", "No host is explicitly registered for that selector")
	if len(candidates) > 1 {
		choices := []any{}
		for _, id := range sortedKeys(candidates) {
			choice := pick(candidates[id], []string{"id", "name", "addresses", "scope"})
			choice["host_id"] = id
			choices = append(choices, choice)
		}
		fail("AMBIGUOUS_SELECTOR", "The address belongs to several registered hosts; choose host_id or provide an explicit scope", record{"candidates": choices})
	}
	for id := range candidates {
		hostID = id
	}
	host := candidates[hostID]
	selector := record{"host_id": hostID}
	if rawAddress != "" {
		selector = record{"address": selectorAddress.String()}
		if hasScope {
			selector["scope"] = scope
		}
	}
	services, bound, management, unknown, conflicted, proof := []any{}, []any{}, []any{}, []any{}, []any{}, []any{}
	proofIDs, conflictIDs, unknownIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	addProof := func(e record) {
		if !proofIDs[idOf(e)] {
			proofIDs[idOf(e)] = true
			proof = append(proof, clone(e))
		}
	}
	for _, sid := range sortedKeys(serviceHosts) {
		if !serviceHosts[sid][hostID] {
			continue
		}
		s := a.state.Entities[sid]
		serviceEntry := clone(s)
		ds := []any{}
		for _, e := range deployments[sid] {
			if text(e["to_id"]) == hostID {
				ds = append(ds, clone(e))
				addProof(e)
			}
		}
		serviceEntry["service"], serviceEntry["deployment_relations"] = clone(s), ds
		services = append(services, serviceEntry)
		for _, e := range serviceExposures[sid] {
			ep := a.state.Entities[text(e["to_id"])]
			addProof(e)
			if len(bindings[idOf(ep)]) == 0 && !unknownIDs[idOf(ep)] {
				entry := clone(ep)
				entry["service_ids"], entry["placement"] = []any{sid}, "unknown"
				unknown = append(unknown, entry)
				unknownIDs[idOf(ep)] = true
			}
			for _, b := range bindings[idOf(ep)] {
				if !serviceHosts[sid][text(b["to_id"])] && !conflictIDs[idOf(ep)] {
					entry := clone(ep)
					entry["reason"] = "Endpoint binding disagrees with the exposing service's recorded deployments"
					entry["service_ids"], entry["binding_relation"], entry["deployment_relations"] = []any{sid}, clone(b), clone(deployments[sid])
					conflicted = append(conflicted, entry)
					conflictIDs[idOf(ep)] = true
					addProof(b)
				}
			}
		}
	}
	for _, endpointID := range sortedKeys(bindings) {
		for _, binding := range bindings[endpointID] {
			if text(binding["to_id"]) != hostID {
				continue
			}
			ep := a.state.Entities[endpointID]
			serviceIDs := []any{}
			contradiction := false
			for _, exposure := range exposures[endpointID] {
				sid := text(exposure["from_id"])
				serviceIDs = append(serviceIDs, sid)
				addProof(exposure)
				if len(serviceHosts[sid]) > 0 && !serviceHosts[sid][hostID] {
					contradiction = true
				}
			}
			addProof(binding)
			if contradiction {
				if !conflictIDs[endpointID] {
					entry := clone(ep)
					entry["service_ids"], entry["binding_relation"], entry["reason"] = serviceIDs, clone(binding), "Endpoint belongs to a service deployed only on another host"
					conflicted = append(conflicted, entry)
					conflictIDs[endpointID] = true
				}
				continue
			}
			entry := clone(ep)
			entry["binding_relation"], entry["service_ids"] = clone(binding), serviceIDs
			if rawAddress == "" {
				entry["matches_selector_address"] = nil
			} else {
				entry["matches_selector_address"] = addressMatches(ep["addresses"], selectorAddress) && (!hasScope || text(ep["scope"]) == scope) && text(ep["scope"]) != ""
			}
			bound = append(bound, entry)
			if text(obj(ep["attributes"])["purpose"]) == "management" {
				management = append(management, clone(entry))
			}
		}
	}
	for _, value := range services {
		entry := obj(value)
		sid := idOf(entry)
		ports, access := []any{}, []any{}
		for _, port := range bound {
			if contains(stringsOf(obj(port)["service_ids"]), sid) {
				ports = append(ports, clone(port))
			}
		}
		for _, port := range management {
			if contains(stringsOf(obj(port)["service_ids"]), sid) {
				access = append(access, clone(port))
			}
		}
		entry["bound_endpoints"], entry["management_access"] = ports, access
	}
	counts := record{"deployed_services": len(services), "bound_endpoints": len(bound), "management_access": len(management), "placement_unknown": len(unknown), "placement_conflicted": len(conflicted), "evidence_edges": len(proof), "accuracy": "exact"}
	truncated := len(services) > 100 || len(bound) > 200 || len(management) > 200 || len(unknown) > 200 || len(conflicted) > 200 || len(proof) > 400
	services, bound, management, unknown, conflicted, proof = capTaskItems(services, 100), capTaskItems(bound, 200), capTaskItems(management, 200), capTaskItems(unknown, 200), capTaskItems(conflicted, 200), capTaskItems(proof, 400)
	out := a.success(record{"selector": selector, "host": clone(host), "deployed_services": services, "bound_endpoints": bound, "management_access": management, "placement_unknown": unknown, "placement_conflicted": conflicted, "evidence_edges": proof, "counts": counts, "truncated": truncated})
	out.Meta["truncated"] = truncated
	out.Warnings = []string{"Only registered deployment and binding records are shown; no live listeners or connectivity were tested."}
	if text(host["scope"]) == "" {
		out.Warnings = append(out.Warnings, "The selected host's address scope is not recorded.")
	}
	if len(conflicted) > 0 {
		out.Warnings = append(out.Warnings, "Conflicting service placement and endpoint binding records were excluded from confirmed management/bound endpoints.")
	}
	if truncated {
		out.Warnings = append(out.Warnings, "Result limits reached; continue with relation list/get using the returned stable IDs.")
	}
	return out
}

func capTaskItems(values []any, maximum int) []any {
	if len(values) > maximum {
		return values[:maximum]
	}
	return values
}

func (a *App) inspectService(in record) Response {
	id := text(in["service_id"])
	service := a.state.Entities[id]
	require(active(service) && text(service["kind"]) == "service", "NOT_FOUND", "service_id must identify a non-deprecated service")
	all := a.activeTaskLinks()
	nodes, edges := map[string]record{id: service}, map[string]record{}
	hosts, endpoints, dependencies, unplaced, misplaced, paths := []any{}, []any{}, []any{}, []any{}, []any{}, []any{}
	truncated := false
	add := func(e record) bool {
		from, to := text(e["from_id"]), text(e["to_id"])
		additional := 0
		if nodes[from] == nil {
			additional++
		}
		if nodes[to] == nil && to != from {
			additional++
		}
		if len(nodes)+additional > 100 || (edges[idOf(e)] == nil && len(edges) >= 200) {
			truncated = true
			return false
		}
		nodes[from], nodes[to], edges[idOf(e)] = a.state.Entities[from], a.state.Entities[to], e
		return true
	}
	for _, e := range all {
		if text(e["from_id"]) != id {
			continue
		}
		target := a.state.Entities[text(e["to_id"])]
		switch text(e["kind"]) {
		case "runs_on":
			if add(e) {
				hosts = append(hosts, clone(target))
			}
		case "exposes":
			if add(e) {
				endpoints = append(endpoints, clone(target))
			}
		case "uses", "depends_on":
			if add(e) {
				dependencies = append(dependencies, record{"entity": clone(target), "relation": clone(e)})
			}
		}
	}
	// Walk only the service's upstream routing chain. Shared proxy hosts/services
	// are context terminals; they do not expand every other hosted application.
	type step struct {
		id    string
		depth int
		edges []string
	}
	queue := []step{}
	for _, value := range endpoints {
		queue = append(queue, step{id: idOf(obj(value))})
	}
	visited := map[string]bool{}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if visited[current.id] || current.depth >= 5 {
			continue
		}
		visited[current.id] = true
		for _, e := range all {
			from, to, kind := text(e["from_id"]), text(e["to_id"]), text(e["kind"])
			if to == current.id && contains([]string{"forwards_to", "routed_by"}, kind) {
				if !add(e) {
					continue
				}
				nextPath := append(append([]string{}, current.edges...), idOf(e))
				queue = append(queue, step{id: from, depth: current.depth + 1, edges: nextPath})
				if text(a.state.Entities[from]["kind"]) == "domain" {
					if len(paths) < 20 {
						paths = append(paths, record{"root_id": id, "entry_id": from, "relation_ids": nextPath})
					} else {
						truncated = true
					}
				}
			}
			if from == current.id && kind == "handled_by" {
				if !add(e) {
					continue
				}
				for _, deployment := range all {
					if text(deployment["kind"]) == "runs_on" && text(deployment["from_id"]) == to {
						add(deployment)
					}
				}
			}
		}
	}
	for _, value := range endpoints {
		ep := obj(value)
		bound := false
		for _, e := range all {
			if text(e["kind"]) == "bound_to" && text(e["from_id"]) == idOf(ep) {
				bound = true
				add(e)
				if len(hosts) > 0 {
					matched := false
					for _, host := range hosts {
						if idOf(obj(host)) == text(e["to_id"]) {
							matched = true
						}
					}
					if !matched {
						misplaced = append(misplaced, record{"endpoint": clone(ep), "binding_relation": clone(e), "reason": "Endpoint binding is outside the service's recorded deployment hosts"})
					}
				}
			}
		}
		if !bound {
			unplaced = append(unplaced, clone(ep))
		}
	}
	ns, es := []any{}, []any{}
	for _, key := range sortedKeys(nodes) {
		ns = append(ns, clone(nodes[key]))
	}
	for _, key := range sortedKeys(edges) {
		es = append(es, clone(edges[key]))
	}
	sort.Slice(paths, func(i, j int) bool { return text(obj(paths[i])["entry_id"]) < text(obj(paths[j])["entry_id"]) })
	accuracy := "exact"
	if truncated {
		accuracy = "lower_bound"
	}
	out := a.success(record{"service": clone(service), "hosts": hosts, "endpoints": endpoints, "dependencies": dependencies, "placement_unknown": unplaced, "placement_conflicted": misplaced, "nodes": ns, "edges": es, "paths": paths, "counts": record{"nodes": len(ns), "edges": len(es), "paths": len(paths), "accuracy": accuracy}, "truncated": truncated})
	out.Meta["truncated"] = truncated
	out.Warnings = []string{"This is a summary of registered records; deployment, dependencies and routing were not verified live."}
	if len(unplaced) > 0 {
		out.Warnings = append(out.Warnings, "Some exposed endpoints have no explicit host binding; their placement is unknown.")
	}
	if len(misplaced) > 0 {
		out.Warnings = append(out.Warnings, "Some exposed endpoints have bindings that disagree with the service's recorded deployments; those records require review.")
	}
	return out
}
