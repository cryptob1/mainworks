package guide

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The guide pages carry the Daily 10 header control like every dashboard view.
func TestDaily10OnGuidePages(t *testing.T) {
	t.Setenv("MW_HELP_DECK", "")
	for _, path := range []string{"/help", "/map", "/architecture"} {
		rec := httptest.NewRecorder()
		Page(rec, httptest.NewRequest("GET", path, nil))
		if body := rec.Body.String(); !strings.Contains(body, `<script defer src="/daily10.js"></script>`) || !strings.Contains(body, `class="help-link"`) {
			t.Fatal(path, "does not load the Daily 10 control")
		}
	}
}
