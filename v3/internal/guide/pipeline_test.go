package guide

import (
	"bytes"
	"strings"
	"testing"
)

// /help, /map and /architecture share the top bar, so each rendered page
// links the delivery pipeline strip in its head. /map feeds it from its own
// state refresh; the others let the strip read the compact state itself.
func TestPipelineStripLinked(t *testing.T) {
	b, err := files.ReadFile("page.html")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("window.mwStateFeed=true")) || !bytes.Contains(b, []byte("new CustomEvent('mw:state'")) {
		t.Fatal("/map must feed the strip from its own state refresh")
	}
	for _, path := range guidePaths {
		head, rest, _ := strings.Cut(fetch(Page, path).Body.String(), "</head>")
		if !strings.Contains(head, `<script defer src="/pipeline.js"></script>`) || !strings.Contains(head, `src="/agents.js"`) || !strings.Contains(rest, "<header>") {
			t.Fatal(path, "misses the top bar pipeline strip")
		}
	}
}
