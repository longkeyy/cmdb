package migrate

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

type publishedPort struct {
	address             string
	port                int
	target              int
	transport, protocol string
	line                int
}

func (b *builder) published(s Source, sec *section, data []byte, serviceID, hostID, hostAddress string) {
	lines := strings.Split(string(data), "\n")
	mapping := regexp.MustCompile(`(?:(\d{1,3}(?:\.\d{1,3}){3}):)?(\d{2,5})\s*(?:→|->|:)\s*(\d{2,5})`)
	listener := regexp.MustCompile(`(\d{1,3}(?:\.\d{1,3}){3}):(\d{2,5})`)
	inFence := false
	for line := sec.start; line <= sec.end && line <= len(lines); line++ {
		value := strings.TrimSpace(lines[line-1])
		if strings.HasPrefix(value, "```") {
			inFence = !inFence
			continue
		}
		if inFence || !(strings.HasPrefix(value, "-") || strings.HasPrefix(value, "**")) {
			continue
		}
		// Copy only numeric listener coordinates from explicit port statements.
		// Auth, backup and historical prose never become current port mappings.
		if !strings.Contains(value, "端口") && !regexp.MustCompile(`^(?:- )?(?:\*\*)?(Web|Git SSH|管理入口|HTTP/SOCKS5|接口|入口|核验日期|验证)`).MatchString(value) {
			continue
		}
		if regexp.MustCompile(`密码|Token|token|DSN|备份|旧端口|原端口`).MatchString(value) {
			continue
		}
		matches := mapping.FindAllStringSubmatch(value, -1)
		seen := map[string]bool{}
		for _, m := range matches {
			port, _ := strconv.Atoi(m[2])
			target, _ := strconv.Atoi(m[3])
			address := m[1]
			if address == "" || address == "0.0.0.0" {
				address = hostAddress
			}
			protocol := "tcp"
			if strings.Contains(value, "Git SSH") {
				protocol = "ssh"
			}
			p := publishedPort{address, port, target, "tcp", protocol, line}
			b.port(s, sec, serviceID, hostID, p)
			seen[fmt.Sprint(address, ":", port)] = true
		}
		for _, m := range listener.FindAllStringSubmatch(value, -1) {
			port, _ := strconv.Atoi(m[2])
			address := m[1]
			if address == "0.0.0.0" {
				address = hostAddress
			}
			if seen[fmt.Sprint(address, ":", port)] {
				continue
			}
			protocol := "tcp"
			if strings.Contains(value, "Git SSH") {
				protocol = "ssh"
			}
			b.port(s, sec, serviceID, hostID, publishedPort{address, port, 0, "tcp", protocol, line})
		}
	}
	// Compose is parsed as YAML and projected to an explicit field whitelist.
	// Environment variables and all other configuration never leave the parser.
	root := goldmark.New().Parser().Parse(text.NewReader(data))
	ast.Walk(root, func(n ast.Node, enter bool) (ast.WalkStatus, error) {
		if !enter {
			return ast.WalkContinue, nil
		}
		code, ok := n.(*ast.FencedCodeBlock)
		if !ok || code.Lines().Len() == 0 {
			return ast.WalkContinue, nil
		}
		line := lineAt(data, code.Lines().At(0).Start)
		if line < sec.start || line > sec.end {
			return ast.WalkContinue, nil
		}
		language := string(code.Language(data))
		if language != "yaml" && language != "yml" && language != "docker-compose" {
			return ast.WalkContinue, nil
		}
		var input strings.Builder
		for i := 0; i < code.Lines().Len(); i++ {
			segment := code.Lines().At(i)
			input.Write(segment.Value(data))
		}
		var compose struct {
			Services map[string]struct {
				Ports []any `yaml:"ports"`
			} `yaml:"services"`
		}
		if yaml.Unmarshal([]byte(input.String()), &compose) != nil {
			return ast.WalkContinue, nil
		}
		for name, service := range compose.Services {
			if len(service.Ports) == 0 {
				continue
			}
			id := serviceID
			if !strings.Contains(normalize(str(b.entities[serviceID]["name"])), normalize(name)) {
				id = "service:" + s.Project + ":" + digest([]byte(serviceID + ":" + name))[:20]
				ev := evidence(s, sec.title, line, line)
				r := b.entity(s, id, "service", name, ev)
				if str(b.entities[serviceID]["status"]) == "stopped" {
					r["status"] = "stopped"
				}
				b.add(r)
				b.edge(s, id, "runs_on", hostID, ev)
				b.edge(s, id, "documented_by", fmt.Sprintf("document:%s:section:%d", s.ID, sec.start), ev)
				sec.ids = append(sec.ids, id)
			}
			for _, value := range service.Ports {
				if p, ok := parsePublished(value, hostAddress, line); ok {
					b.port(s, sec, id, hostID, p)
				}
			}
		}
		return ast.WalkContinue, nil
	})
}
func normalize(s string) string {
	r := regexp.MustCompile(`[^a-z0-9]+`)
	return r.ReplaceAllString(strings.ToLower(s), "")
}
func parsePublished(value any, hostAddress string, line int) (publishedPort, bool) {
	p := publishedPort{address: hostAddress, transport: "tcp", protocol: "tcp", line: line}
	if m, ok := value.(map[string]any); ok {
		p.port, _ = strconv.Atoi(fmt.Sprint(m["published"]))
		p.target, _ = strconv.Atoi(fmt.Sprint(m["target"]))
		if addr, ok := m["host_ip"].(string); ok && addr != "" && addr != "0.0.0.0" {
			p.address = addr
		}
		if m["protocol"] == "udp" {
			p.transport = "udp"
			p.protocol = "udp"
		}
		return p, p.port >= 1 && p.port <= 65535
	}
	raw, ok := value.(string)
	if !ok {
		return p, false
	}
	parts := strings.SplitN(raw, "/", 2)
	if len(parts) == 2 && parts[1] == "udp" {
		p.transport = "udp"
		p.protocol = "udp"
	}
	fields := strings.Split(parts[0], ":")
	if len(fields) < 2 || len(fields) > 3 {
		return p, false
	}
	p.port, _ = strconv.Atoi(fields[len(fields)-2])
	p.target, _ = strconv.Atoi(fields[len(fields)-1])
	if len(fields) == 3 && fields[0] != "0.0.0.0" && fields[0] != "" {
		p.address = fields[0]
	}
	return p, p.port >= 1 && p.port <= 65535 && p.target >= 1 && p.target <= 65535
}
func (b *builder) port(s Source, sec *section, serviceID, hostID string, p publishedPort) {
	ip, e := netip.ParseAddr(p.address)
	if e != nil || ip.IsUnspecified() || p.port < 1 || p.port > 65535 {
		return
	}
	if !ip.IsLoopback() {
		belongs := false
		for _, address := range stringList(b.entities[hostID]["addresses"]) {
			if address == p.address {
				belongs = true
			}
		}
		if !belongs {
			return
		}
	}
	id := "endpoint:" + s.Project + ":" + digest([]byte(serviceID + ":" + p.address + ":" + strconv.Itoa(p.port) + ":" + p.transport))[:20]
	if b.entities[id] != nil {
		return
	}
	ev := evidence(s, sec.title, p.line, p.line)
	r := b.entity(s, id, "endpoint", fmt.Sprintf("%s %s:%d", str(b.entities[serviceID]["name"]), p.address, p.port), ev)
	r["addresses"] = []string{p.address}
	r["port"] = p.port
	r["protocol"] = p.protocol
	r["scope"] = "host:" + hostID
	if !ip.IsLoopback() {
		r["scope"] = b.entities[hostID]["scope"]
	}
	attrs := r["attributes"].(Record)
	attrs["transport"] = p.transport
	if p.target > 0 {
		attrs["container_port"] = p.target
	}
	if str(b.entities[serviceID]["status"]) == "stopped" {
		r["status"] = "stopped"
	}
	b.add(r)
	b.edge(s, serviceID, "exposes", id, ev)
	b.edge(s, id, "bound_to", hostID, ev)
	sec.ids = append(sec.ids, id)
}
