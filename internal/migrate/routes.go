package migrate

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

var caddyMapping = regexp.MustCompile("^- Caddy: `([0-9.]+):/etc/caddy/conf\\.d/([^` /]+)\\.conf` → `([0-9.]+|localhost):([0-9]+)`")
var proxyMapping = regexp.MustCompile("(?:Caddy|配置)[：:] `([0-9.]+):/etc/caddy/conf\\.d/([^` /]+)\\.conf`，`reverse_proxy ([0-9.]+|localhost):([0-9]+)`")
var aliasProxyMapping = regexp.MustCompile("^- (h[0-9]+) 配置 `/etc/caddy/conf\\.d/([^` /]+)\\.conf`[：:]`reverse_proxy ([0-9.]+|localhost):([0-9]+)`")
var directMapping = regexp.MustCompile("^- `([^` /]+)` → `(localhost|127\\.0\\.0\\.1):([0-9]+)`")

func (b *builder) routes(s Source, data []byte, sections []*section) {
	lines := strings.Split(string(data), "\n")
	for _, sec := range sections {
		if sec.category == "sensitive_omitted" || historical.MatchString(sec.title) {
			continue
		}
		proxyAddress := ""
		if m := ipPattern.FindString(sec.title); m != "" {
			proxyAddress = m
		}
		inFence := false
		historicalBlock := false
		for line := sec.start; line <= sec.end && line <= len(lines); line++ {
			value := strings.TrimSpace(lines[line-1])
			if strings.HasPrefix(value, "```") || strings.HasPrefix(value, "~~~") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			if strings.HasPrefix(value, "**") {
				historicalBlock = regexp.MustCompile(`历史|回滚|示例|废弃|停用`).MatchString(value)
			}
			if historicalBlock {
				continue
			}
			m := caddyMapping.FindStringSubmatch(value)
			if len(m) == 0 {
				m = proxyMapping.FindStringSubmatch(value)
			}
			if len(m) == 0 {
				if alias := aliasProxyMapping.FindStringSubmatch(value); len(alias) > 0 {
					if host := b.entities[b.aliases[alias[1]]]; host != nil {
						addresses := stringList(host["addresses"])
						if len(addresses) > 0 {
							m = []string{alias[0], addresses[0], alias[2], alias[3], alias[4]}
						}
					}
				}
			}
			var proxy, domain, address, rawPort string
			if len(m) > 0 {
				proxy, domain, address, rawPort = m[1], m[2], m[3], m[4]
			} else if m := directMapping.FindStringSubmatch(value); len(m) > 0 && strings.Contains(sec.title, "Caddy 配置") {
				proxy, domain, address, rawPort = proxyAddress, m[1], m[2], m[3]
			} else {
				continue
			}
			if !domainPattern.MatchString(domain) {
				continue
			}
			port, _ := strconv.Atoi(rawPort)
			if port < 1 || port > 65535 {
				continue
			}
			proxyHost := b.hosts[proxy]
			if proxyHost == "" {
				continue
			}
			if address == "localhost" {
				address = "127.0.0.1"
			}
			ip, e := netip.ParseAddr(address)
			if e != nil {
				continue
			}
			ev := evidence(s, sec.title, line, line)
			domainID := "domain:" + s.Project + ":" + domain
			if b.entities[domainID] == nil {
				b.add(b.entity(s, domainID, "domain", domain, ev))
			}
			proxyService := "service:" + s.Project + ":caddy:" + strings.ReplaceAll(proxy, ".", "-")
			if b.entities[proxyService] == nil {
				b.add(b.entity(s, proxyService, "service", "Caddy "+proxy, ev))
				b.edge(s, proxyService, "runs_on", proxyHost, ev)
			}
			boundHost := b.hosts[address]
			scope := "public"
			if ip.IsPrivate() {
				scope = "lan"
			}
			if ip.IsLoopback() {
				boundHost = proxyHost
				scope = "host:" + proxyHost
			}
			endpointID := ""
			matches := []string{}
			for id, r := range b.entities {
				if str(r["kind"]) != "endpoint" || fmt.Sprint(r["port"]) != rawPort {
					continue
				}
				if str(r["protocol"]) == "udp" || str(r["attributes"].(Record)["transport"]) == "udp" {
					continue
				}
				for _, addr := range stringList(r["addresses"]) {
					if addr == address && str(r["scope"]) == scope {
						matches = append(matches, id)
					}
				}
			}
			if len(matches) == 1 {
				endpointID = matches[0]
			} else {
				if len(matches) > 1 {
					b.plan.Conflicts = append(b.plan.Conflicts, Record{"code": "AMBIGUOUS_ENDPOINT_ASSOCIATION", "source_id": s.ID, "line": line, "endpoint_ids": matches, "reason": "Multiple recorded TCP endpoints match the route; provide an explicit mapping before applying"})
				}
				endpointID = "endpoint:" + s.Project + ":upstream:" + digest([]byte(scope + ":" + address + ":" + rawPort))[:20]
				if b.entities[endpointID] == nil {
					endpoint := b.entity(s, endpointID, "endpoint", address+":"+rawPort, ev)
					endpoint["addresses"] = []string{address}
					endpoint["scope"] = scope
					endpoint["port"] = port
					endpoint["protocol"] = "tcp"
					b.add(endpoint)
					if boundHost != "" {
						b.edge(s, endpointID, "bound_to", boundHost, ev)
					}
				}
			}
			routeID := "route:" + s.Project + ":" + digest([]byte(proxy + ":" + domain + ":" + address + ":" + rawPort))[:20]
			route := b.entity(s, routeID, "route", domain+" → "+address+":"+rawPort, ev)
			route["scope"] = "host:" + proxyHost
			route["attributes"].(Record)["purpose"] = "documented Caddy virtual host"
			b.add(route)
			b.edge(s, domainID, "routed_by", routeID, ev)
			b.edge(s, routeID, "handled_by", proxyService, ev)
			b.edge(s, routeID, "forwards_to", endpointID, ev)
			sec.ids = append(sec.ids, routeID)
			sec.category = "structured"
		}
	}
}
func stringList(v any) []string {
	if a, ok := v.([]string); ok {
		return a
	}
	r := []string{}
	if a, ok := v.([]any); ok {
		for _, v := range a {
			r = append(r, str(v))
		}
	}
	return r
}
