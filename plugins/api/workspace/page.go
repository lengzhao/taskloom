package workspace

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed app
var assets embed.FS

// Source files inlined into the page, relative to app/. The CSP only allows
// inline styles and scripts, so they are concatenated in this order.
var (
	styleFiles  = []string{"css/tokens.css", "css/base.css", "css/shell.css", "css/list.css", "css/detail.css", "css/pages.css"}
	scriptFiles = []string{"js/core.js", "js/ui.js", "js/router.js", "js/changes.js", "js/tasklist.js", "js/markdown.js", "js/detail.js", "js/result.js", "js/inbox.js", "js/palette.js", "js/pages.js", "js/members.js", "js/connect.js", "js/main.js"}
)

// page is the assembled workbench, built once at process start.
var page []byte

func init() {
	sub, err := fs.Sub(assets, "app")
	if err == nil {
		page, err = buildPage(sub, styleFiles, scriptFiles)
	}
	if err != nil {
		panic(err)
	}
}

// buildPage inlines styles and scripts into the skeleton's markers.
func buildPage(fsys fs.FS, styles, scripts []string) ([]byte, error) {
	skeleton, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return nil, err
	}
	html := string(skeleton)
	for _, p := range []struct {
		marker, tag string
		files       []string
	}{{"<!--STYLES-->", "style", styles}, {"<!--SCRIPTS-->", "script", scripts}} {
		if !strings.Contains(html, p.marker) {
			return nil, fmt.Errorf("index.html lacks %s", p.marker)
		}
		var b strings.Builder
		b.WriteString("<" + p.tag + ">\n")
		for _, f := range p.files {
			data, err := fs.ReadFile(fsys, f)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", f, err)
			}
			b.Write(data)
			b.WriteString("\n")
		}
		b.WriteString("</" + p.tag + ">")
		html = strings.Replace(html, p.marker, b.String(), 1)
	}
	return []byte(html), nil
}
