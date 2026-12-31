package lark

import (
	"net/url"
	"regexp"
	"strings"
)

type span struct {
	value, href string
	bold        bool
}

var (
	heading     = regexp.MustCompile(`^#{1,6}[ \t]+`)
	inlineToken = regexp.MustCompile("\x60([^\x60]+)\x60|" + `\*\*([^*]+)\*\*|\[([^\[\]]+)\]\((https?://[^\s<>()]+(?:\([^\s<>()]*\)[^\s<>()]*)*)\)`)
)

// Parse only display markup. Raw HTML and mention tags are always data.
func bodySpans(body string) []span {
	var parts []span
	var run strings.Builder
	add := func(s, href string, bold bool) {
		if s == "" {
			return
		}
		if n := len(parts); n > 0 && href == "" && parts[n-1].href == "" && parts[n-1].bold == bold {
			if run.Len() == 0 {
				run.WriteString(parts[n-1].value)
			}
			run.WriteString(s)
			parts[n-1].value = run.String()
		} else {
			run.Reset()
			parts = append(parts, span{s, href, bold})
		}
	}
	fenced := false
	for i, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if i > 0 {
			add("\n", "", false)
		}
		if strings.HasPrefix(strings.TrimSpace(line), "\x60\x60\x60") {
			fenced = !fenced
			add(line, "", false)
			continue
		}
		if fenced {
			add(line, "", false)
			continue
		}
		h := heading.FindString(line)
		line = strings.TrimPrefix(line, h)
		if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
			line = "• " + line[2:]
		}
		for {
			m := inlineToken.FindStringSubmatchIndex(line)
			if m == nil {
				break
			}
			add(line[:m[0]], "", h != "")
			switch {
			case m[2] >= 0:
				add(line[m[2]:m[3]], "", h != "")
			case m[4] >= 0:
				add(line[m[4]:m[5]], "", true)
			default:
				target := line[m[8]:m[9]]
				if u, err := url.Parse(target); err == nil && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(target, "\\\"'") {
					add(line[m[6]:m[7]], target, h != "")
				} else {
					add(line[m[0]:m[1]], "", h != "")
				}
			}
			line = line[m[1]:]
		}
		add(line, "", h != "")
	}
	return parts
}

func bodyCard(prefix, body string) obj {
	parts := bodySpans(body)
	if len(parts) == 0 || len(parts) == 1 && !parts[0].bold && parts[0].href == "" && parts[0].value == body {
		return obj{"tag": "div", "text": text(prefix + body)}
	}
	var b strings.Builder
	b.WriteString(escapeMarkdown(prefix))
	if prefix != "" && len(parts) > 0 && parts[0].bold {
		b.WriteByte('\n')
	}
	for _, p := range parts {
		s := escapeMarkdown(p.value)
		if p.href != "" {
			s = "[" + s + "](" + strings.NewReplacer("(", "%28", ")", "%29").Replace(p.href) + ")"
		}
		if p.bold {
			s = "**" + s + "**"
		}
		b.WriteString(s)
	}
	return markdown(b.String())
}

func bodyPost(prefix, body string) []obj {
	parts := bodySpans(body)
	if len(parts) > 128 {
		return []obj{{"tag": "text", "text": prefix + body}}
	}
	if len(parts) > 0 && !parts[0].bold && parts[0].href == "" {
		prefix += parts[0].value
		parts = parts[1:]
	} else if len(parts) > 0 && parts[0].bold {
		prefix += "\n"
	}
	nodes := []obj{{"tag": "text", "text": prefix}}
	for _, p := range parts {
		node := obj{"tag": "text", "text": p.value}
		if p.href != "" {
			node["tag"] = "a"
			node["href"] = p.href
		}
		if p.bold {
			node["style"] = []string{"bold"}
		}
		nodes = append(nodes, node)
	}
	return nodes
}
