package discovery

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var errCaddyPartial = errors.New("Caddyfile discovery incomplete: unsupported or malformed configuration")

// ReadCaddyfile reports literal site/upstream pairs without executing Caddy,
// resolving imports or expanding variables. An error can accompany partial results.
func ReadCaddyfile(path string) ([]ProxyRoute, error) {
	data, err := readProxyConfig(path)
	if err != nil {
		return nil, fmt.Errorf("Caddyfile: %w", err)
	}
	p := caddyReader{seen: make(map[ProxyRoute]bool)}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		words, err := caddyFields(scanner.Text())
		if err != nil {
			return p.routes, err
		}
		for len(words) > 0 {
			i := slices.IndexFunc(words, func(w string) bool { return w == "{" || w == "}" })
			if i < 0 {
				i = len(words)
			}
			open := i < len(words) && words[i] == "{"
			if i > 0 || open {
				if err := p.statement(words[:i], open); err != nil {
					return p.routes, err
				}
			}
			if i == len(words) {
				break
			}
			if !open {
				if len(p.blocks) == 0 || p.implicit && len(p.blocks) == 1 {
					return p.routes, errCaddyPartial
				}
				if p.blocks[len(p.blocks)-1] == "needs-upstream" {
					p.partial = true
				}
				p.blocks = p.blocks[:len(p.blocks)-1]
				if len(p.blocks) == 0 {
					p.domains = nil
				}
			}
			words = words[i+1:]
		}
	}
	if scanner.Err() != nil || p.partial || p.continued || len(p.blocks) != 0 && !(p.implicit && len(p.blocks) == 1) {
		return p.routes, errCaddyPartial
	}
	return p.routes, nil
}

// Keep quoted arguments opaque, including braces and comment markers. Stop at
// unsupported multiline strings instead of interpreting their bodies as directives.
func caddyFields(line string) ([]string, error) {
	var words []string
	for {
		line = strings.TrimLeftFunc(line, unicode.IsSpace)
		if line == "" || line[0] == '#' {
			return words, nil
		}
		if strings.HasPrefix(line, "<<") {
			return nil, errCaddyPartial
		}
		var word string
		if line[0] == '"' || line[0] == '`' {
			quoted, err := strconv.QuotedPrefix(line)
			if err != nil {
				return nil, errCaddyPartial
			}
			word = quoted
		} else {
			i := strings.IndexFunc(line, unicode.IsSpace)
			if i < 0 {
				i = len(line)
			}
			word = line[:i]
			if strings.HasSuffix(word, `\`) {
				return nil, errCaddyPartial
			}
		}
		words = append(words, word)
		line = line[len(word):]
	}
}

type caddyReader struct {
	blocks    []string
	domains   []string
	continued bool // comma-separated site list across lines
	implicit  bool // single site without outer braces
	partial   bool
	pairs     int
	seen      map[ProxyRoute]bool
	routes    []ProxyRoute
}

func (p *caddyReader) statement(words []string, open bool) error {
	if len(p.blocks) >= 32 {
		return errCaddyPartial
	}
	if len(words) == 0 {
		if len(p.blocks) != 0 || p.continued {
			return errCaddyPartial
		}
		p.blocks = append(p.blocks, "ignore") // global options
		return nil
	}
	name := words[0]
	next := "ignore"
	switch {
	case name == "import":
		p.partial = true
	case len(p.blocks) == 0:
		if strings.HasPrefix(name, "(") && strings.HasSuffix(name, ")") && open {
			break // snippet definition
		}
		for _, word := range words {
			for address := range strings.SplitSeq(word, ",") {
				if address == "" {
					continue
				}
				domain := proxySite(caddyLiteral(address), true)
				if domain == "" {
					p.partial = true
					continue
				}
				if len(p.domains) >= maxProxyRoutes {
					return errCaddyPartial
				}
				p.domains = append(p.domains, domain)
			}
		}
		p.continued = !open && strings.HasSuffix(words[len(words)-1], ",")
		if p.continued {
			return nil
		}
		p.implicit = !open
		open = true
		next = "site"
	case p.blocks[len(p.blocks)-1] == "site":
		switch name {
		case "handle", "handle_path", "handle_errors", "route":
			next = "site"
		case "reverse_proxy":
			next = "proxy"
			args := words[1:]
			if len(args) > 0 && (args[0] == "*" || strings.HasPrefix(args[0], "/") || strings.HasPrefix(args[0], "@")) {
				args = args[1:]
			}
			if len(args) == 0 && open {
				next = "needs-upstream"
			} else if err := p.upstreams(args); err != nil {
				return err
			}
		}
	case p.blocks[len(p.blocks)-1] == "proxy" || p.blocks[len(p.blocks)-1] == "needs-upstream":
		switch name {
		case "to":
			p.blocks[len(p.blocks)-1] = "proxy"
			if err := p.upstreams(words[1:]); err != nil {
				return err
			}
		case "dynamic":
			p.partial = true
		}
	}
	if open {
		p.blocks = append(p.blocks, next)
	}
	return nil
}

func caddyLiteral(word string) string {
	if len(word) >= 2 && (word[0] == '"' || word[0] == '`') && word[0] == word[len(word)-1] {
		return word[1 : len(word)-1]
	}
	return word
}

func (p *caddyReader) upstreams(args []string) error {
	if len(args) == 0 {
		p.partial = true
	}
	// Reject a malformed directive as a whole. Adjacent text in a template or
	// credential must not turn into a bare host using the default HTTP port.
	for i, arg := range args {
		args[i] = proxyUpstream(caddyLiteral(arg))
		if args[i] == "" {
			p.partial = true
			return nil
		}
	}
	for _, upstream := range args {
		// Bound the Cartesian product, including repeated addresses.
		p.pairs += len(p.domains)
		if p.pairs > maxProxyRoutes {
			return errors.New("Caddyfile discovery capped at 512 site/upstream pairs")
		}
		for _, domain := range p.domains {
			route := ProxyRoute{Domain: domain, Upstream: upstream}
			if !p.seen[route] {
				p.seen[route] = true
				p.routes = append(p.routes, route)
			}
		}
	}
	return nil
}
