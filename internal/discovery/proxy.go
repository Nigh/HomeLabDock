package discovery

import (
	"cmp"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxServicePorts = 128
	maxProxyDomains = 32
	maxProxyRoutes  = 512
)

type ProxyDomain struct {
	Domain string `json:"domain"`
	Source string `json:"source"`
}

type ProxyRoute struct {
	Domain   string `json:"domain"`
	Upstream string `json:"upstream"`
}

var (
	dnsLabel      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	traefikRouter = regexp.MustCompile(`(?i)^traefik\.http\.routers\.[a-z0-9_-]+\.rule$`)
	caddySite     = regexp.MustCompile(`^caddy(_[0-9]+)?$`)
)

func validProxyDomain(domain string) bool {
	if domain == "localhost" {
		return true
	}
	name := strings.TrimPrefix(domain, "*.")
	if len(domain) > 253 || !strings.Contains(name, ".") {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validProxyPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0 && len(port) <= 5
}

// Only Caddyfile site keys may include a path. Never report it as part of the domain.
func proxySite(address string, allowPath bool) string {
	address = strings.ToLower(address)
	if scheme, target, ok := strings.Cut(address, "://"); ok {
		if scheme != "http" && scheme != "https" {
			return ""
		}
		address = target
	}
	if allowPath {
		if strings.ContainsAny(address, "?#{}") {
			return ""
		}
		address, _, _ = strings.Cut(address, "/")
	}
	host, port, ok := strings.Cut(address, ":")
	if ok && !validProxyPort(port) {
		return ""
	}
	host = strings.TrimSuffix(host, ".")
	if !validProxyDomain(host) {
		return ""
	}
	return host
}

func proxyUpstream(address string) string {
	if len(address) > 267 {
		return ""
	}
	address = strings.ToLower(address)
	port := "80"
	if scheme, target, ok := strings.Cut(address, "://"); ok {
		switch scheme {
		case "https":
			port = "443"
		case "http", "h2c":
		default:
			return ""
		}
		address = target
	}
	host := address
	if strings.HasSuffix(address, "]") && strings.HasPrefix(address, "[") {
		host = address[1 : len(address)-1]
	} else if strings.Contains(address, ":") {
		var err error
		host, port, err = net.SplitHostPort(address)
		if err != nil || !validProxyPort(port) {
			return ""
		}
	}
	if strings.HasPrefix(address, "[") {
		if !strings.Contains(host, ":") || net.ParseIP(host) == nil {
			return ""
		}
	} else if !validUpstreamHost(host) {
		return ""
	}
	return net.JoinHostPort(host, port)
}

func validUpstreamHost(host string) bool {
	// Compose names can contain underscores; DNS hostnames cannot.
	if strings.Contains(host, "_") {
		return dockerLabelValue.MatchString(host) && !strings.Contains(host, "..")
	}
	return dnsLabel.MatchString(host) || !strings.HasPrefix(host, "*.") && validProxyDomain(host)
}

func dockerProxyDomains(labels map[string]string) ([]ProxyDomain, bool) {
	var keys []string
	var disabled bool
	for key, value := range labels {
		if strings.EqualFold(key, "traefik.enable") && strings.EqualFold(value, "false") {
			disabled = true
		}
		if caddySite.MatchString(key) || traefikRouter.MatchString(key) {
			keys = append(keys, key)
		}
	}
	// Bound the output deterministically even when the Docker label map changes order.
	slices.Sort(keys)
	var domains []ProxyDomain
	var capped bool
	add := func(domain, source string) {
		entry := ProxyDomain{Domain: domain, Source: source}
		if !validProxyDomain(domain) || slices.Contains(domains, entry) {
			return
		}
		if len(domains) == maxProxyDomains {
			capped = true
			return
		}
		domains = append(domains, entry)
	}
	for _, key := range keys {
		value := labels[key]
		if len(value) > 8192 {
			capped = true
			continue
		}
		if caddySite.MatchString(key) {
			for _, word := range strings.Fields(value) {
				for address := range strings.SplitSeq(word, ",") {
					add(proxySite(address, false), "caddy")
				}
			}
		} else if !disabled {
			traefikHosts(value, add)
		}
	}
	slices.SortFunc(domains, func(a, b ProxyDomain) int {
		return cmp.Or(strings.Compare(a.Domain, b.Domain), strings.Compare(a.Source, b.Source))
	})
	return domains, capped
}

// Traefik rules use Go expression syntax. Only visit positive Host calls, never
// text inside another matcher (e.g. a header), regexes or negated expressions.
func traefikHosts(rule string, add func(string, string)) {
	expr, err := parser.ParseExpr(rule)
	if err != nil {
		return
	}
	ast.Inspect(expr, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.ParenExpr:
			return true
		case *ast.BinaryExpr:
			return n.Op == token.LAND || n.Op == token.LOR
		case *ast.CallExpr:
			name, ok := n.Fun.(*ast.Ident)
			if !ok || name.Name != "Host" {
				return false
			}
			for _, arg := range n.Args {
				if literal, ok := arg.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					host := strings.ToLower(literal.Value[1 : len(literal.Value)-1])
					add(strings.TrimSuffix(host, "."), "traefik")
				}
			}
		}
		return false
	})
}

// Neither configuration text nor file paths should reach collector errors.
func readProxyConfig(path string) ([]byte, error) {
	const limit = 1 << 20
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("expected a regular file no larger than 1 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open file")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return nil, errors.New("cannot read file within 1 MiB limit")
	}
	return data, nil
}
