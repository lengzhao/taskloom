package workspace

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestBuildPageInlinesInOrder(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<head><!--STYLES--></head><body><!--SCRIPTS--></body>")},
		"a.css":      {Data: []byte("a{}")}, "b.css": {Data: []byte("b{}")},
		"x.js": {Data: []byte("var x=1;")}, "y.js": {Data: []byte("var y=x;")},
	}
	b, err := buildPage(fsys, []string{"a.css", "b.css"}, []string{"x.js", "y.js"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"<style>\na{}\nb{}\n</style>", "<script>\nvar x=1;\nvar y=x;\n</script>"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q: %s", want, s)
		}
	}
	if strings.Contains(s, "<!--STYLES-->") || strings.Contains(s, "<!--SCRIPTS-->") {
		t.Errorf("markers remain: %s", s)
	}
}

func TestBuildPageRejectsMissingFile(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("<!--STYLES--><!--SCRIPTS-->")}}
	_, err := buildPage(fsys, nil, []string{"z.js"})
	if err == nil || !strings.Contains(err.Error(), "z.js") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildPageRejectsMissingMarker(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("<!--STYLES-->")}}
	if _, err := buildPage(fsys, nil, nil); err == nil {
		t.Fatal("want error for missing <!--SCRIPTS-->")
	}
}

func TestPageIsSelfContained(t *testing.T) {
	s := string(page)
	for _, bad := range []string{`src="http`, `href="http`, "<link", "@import", "url(http", "<!--STYLES-->", "<!--SCRIPTS-->"} {
		if strings.Contains(s, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
}
