package migrate

import (
	"net/netip"
	"sort"

	"gopkg.in/yaml.v3"
)

type inventoryReference struct {
	source                       Source
	alias, address, registration string
	alternates                   []string
}

func (b *builder) inventory(s Source, data []byte) {
	// Private Ansible access variables are deliberately never retained.
	var root map[string]any
	if yaml.Unmarshal(data, &root) != nil {
		b.plan.Conflicts = append(b.plan.Conflicts, Record{"code": "INVALID_INVENTORY", "source_id": s.ID})
		return
	}
	count := 0
	var walk func(map[string]any)
	walk = func(m map[string]any) {
		if hosts, ok := m["hosts"].(map[string]any); ok {
			for alias, value := range hosts {
				attrs, ok := value.(map[string]any)
				if !ok {
					continue
				}
				address := str(attrs["ansible_host"])
				if _, e := netip.ParseAddr(address); e != nil {
					continue
				}
				ref := inventoryReference{source: s, alias: alias, address: address, registration: str(attrs["cmdb_registration"])}
				if a, ok := attrs["cmdb_alternate_addresses"].([]any); ok {
					for _, v := range a {
						if _, e := netip.ParseAddr(str(v)); e == nil {
							ref.alternates = append(ref.alternates, str(v))
						}
					}
				}
				sort.Strings(ref.alternates)
				b.references = append(b.references, ref)
				count++
			}
		}
		if children, ok := m["children"].(map[string]any); ok {
			for _, v := range children {
				if child, ok := v.(map[string]any); ok {
					walk(child)
				}
			}
		}
	}
	for _, v := range root {
		if m, ok := v.(map[string]any); ok {
			walk(m)
		}
	}
	b.plan.Coverage = append(b.plan.Coverage, Record{"source_id": s.ID, "category": "cross_reference_only", "host_references": count, "reason": "Inventory is checked for aliases, alternate addresses and registration discrepancies; private access variables omitted"})
}
func (b *builder) review(key, decision string) bool {
	for _, r := range b.plan.Reviews {
		if r.Key == key && r.Decision == decision && len(r.Reason) > 0 && len(r.Reason) <= 1000 {
			return true
		}
	}
	return false
}
func (b *builder) crossCheckInventory() {
	sort.Slice(b.references, func(i, j int) bool {
		return b.references[i].source.ID+":"+b.references[i].alias < b.references[j].source.ID+":"+b.references[j].alias
	})
	for _, ref := range b.references {
		hostID := b.hosts[ref.address]
		key := "inventory:" + ref.source.ID + ":" + ref.alias
		if hostID == "" {
			b.plan.Coverage = append(b.plan.Coverage, Record{"source_id": ref.source.ID, "alias": ref.alias, "address": ref.address, "category": "cross_reference_only", "reason": "No authoritative ledger host; inventory dependency is not promoted to an asset"})
			continue
		}
		host := b.entities[hostID]
		aliases, _ := host["aliases"].([]string)
		host["aliases"] = append(aliases, ref.alias)
		if ref.registration == "dependency_only" {
			issue := key + ":registration"
			if b.review(issue, "prefer_ledger") {
				b.plan.Coverage = append(b.plan.Coverage, Record{"key": issue, "category": "reviewed_discrepancy", "decision": "prefer_ledger", "entity_id": hostID})
			} else {
				b.plan.Conflicts = append(b.plan.Conflicts, Record{"key": issue, "code": "REGISTRATION_DISCREPANCY", "entity_id": hostID, "reason": "Inventory says dependency_only; authoritative ledger explicitly lists a host", "allowed_decision": "prefer_ledger"})
			}
		}
		for _, address := range ref.alternates {
			otherID := b.hosts[address]
			if otherID == "" {
				continue
			}
			issue := key + ":alternate:" + address
			if otherID == hostID && b.aliases[address] == hostID && b.aliases[ref.address] == hostID {
				b.plan.Coverage = append(b.plan.Coverage, Record{"key": issue, "category": "reviewed_identity", "decision": "merge_explicit_aliases", "entity_id": hostID})
				continue
			}
			if b.review(issue, "keep_distinct_unverified") {
				for _, id := range []string{hostID, otherID} {
					r := b.entities[id]
					r["verification"] = "conflicted"
					r["attributes"].(Record)["notes"] = "Inventory reports an alternate-address identity. Separate ledger records retained in the shadow candidate pending live identity verification."
				}
				b.plan.Coverage = append(b.plan.Coverage, Record{"key": issue, "category": "identity_pending_live_verification", "decision": "keep_distinct_unverified", "entity_ids": []string{hostID, otherID}})
			} else {
				b.plan.Conflicts = append(b.plan.Conflicts, Record{"key": issue, "code": "ALTERNATE_ADDRESS_IDENTITY", "entity_ids": []string{hostID, otherID}, "reason": "Inventory reports an alternate address but ledger lists separate identities", "allowed_decisions": []string{"host_aliases explicit merge", "keep_distinct_unverified"}})
			}
		}
	}
}
