package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installProject registers one project's dashboard exactly as mw serve does,
// with its own feature map, optional V2 case archive and bound repository.
func installProject(t *testing.T, mapJSON, archiveJSON, repo string) *http.ServeMux {
	t.Helper()
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "map.json")
	if err := os.WriteFile(mapPath, []byte(mapJSON), 0600); err != nil {
		t.Fatal(err)
	}
	archive := ""
	if archiveJSON != "" {
		archive = filepath.Join(dir, "cases.json")
		if err := os.WriteFile(archive, []byte(archiveJSON), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := http.NewServeMux()
	if err := RegisterProject(m, mapPath, archive, "", repo); err != nil {
		t.Fatal(err)
	}
	return m
}

func installGet(m *http.ServeMux, url string) (int, string) {
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
	return w.Code, w.Body.String()
}

const (
	freshMap    = `{"repository":"org/fresh","featureMap":[{"name":"Checkout","workIDs":[1],"flows":[{"name":"Pay fresh","steps":["Open cart"],"expected":"Paid","proofs":["checkout"]}]}]}`
	upgradedMap = `{"repository":"org/upgraded","featureMap":[{"name":"Checkout","workIDs":[1],"archiveKeys":["GY-8"],"flows":[{"name":"Pay upgraded","steps":["Open cart"],"expected":"Paid","proofs":["checkout"]}]}]}`
	otherMap    = `{"repository":"org/other","featureMap":[{"name":"Checkout","flows":[{"name":"Pay other","proofs":["checkout"]}]}]}`

	upgradedArchive = `{"projectRepo":"/srv/upgraded.git","repository":"org/upgraded","takenAt":"2026-12-13T22:19:36Z","work":[{"key":"GY-8","title":"Upgraded history","stage":"done","note":"secret-draft-upgraded"}],"cases":[{"id":"checkout","title":"Upgraded checkout case","target":"uat","result":"pass","runs":2,"command":"secret-draft-command","steps":[{"input":"secret-evidence-upgraded"}]}]}`
	otherArchive    = `{"projectRepo":"/srv/other.git","repository":"org/other","takenAt":"2026-12-14T08:00:00Z","work":[{"key":"GY-8","title":"Other history","stage":"held","note":"secret-draft-other"}],"cases":[{"id":"checkout","title":"Other checkout case","target":"uat","result":"fail","runs":1,"command":"secret-evidence-other"}]}`
)

// Values that must never be served by any installation. Generic words such as
// "private" or "org/" appear in the shared page markup, so check exact tokens.
var installLeaks = []string{"secret-", "/srv/", "org/fresh", "org/upgraded", "org/other"}

// A fresh project without imported history and two upgraded projects whose
// histories reuse the same case ID and work key share one dashboard binary.
// Each installation must show only its own map, cases and work, and never
// publish private draft text or evidence fields.
func TestFreshAndUpgradedInstallationsStaySeparate(t *testing.T) {
	fresh := installProject(t, freshMap, "", "/srv/fresh.git")
	upgraded := installProject(t, upgradedMap, upgradedArchive, "/srv/upgraded.git")
	other := installProject(t, otherMap, otherArchive, "/srv/other.git")

	for name, m := range map[string]*http.ServeMux{"fresh": fresh, "upgraded": upgraded, "other": other} {
		for _, url := range []string{"/product", "/product/quality", "/api/case-archive", "/api/work-archive"} {
			code, body := installGet(m, url)
			if code != 200 {
				t.Fatalf("%s %s: status %d", name, url, code)
			}
			for _, leak := range installLeaks {
				if strings.Contains(body, leak) {
					t.Fatalf("%s %s leaked %q", name, url, leak)
				}
			}
		}
	}

	// Current flows come from each project's own map, independent of history.
	for m, want := range map[*http.ServeMux]string{fresh: "Pay fresh", upgraded: "Pay upgraded", other: "Pay other"} {
		_, body := installGet(m, "/product/quality")
		if !strings.Contains(body, want) {
			t.Fatalf("quality page misses its own flow %q", want)
		}
		for _, foreign := range []string{"Pay fresh", "Pay upgraded", "Pay other"} {
			if foreign != want && strings.Contains(body, foreign) {
				t.Fatalf("quality page for %q shows %q", want, foreign)
			}
		}
	}

	// The fresh installation has no imported cases or work at all.
	if _, body := installGet(fresh, "/api/case-archive"); strings.Contains(body, `"ID"`) || strings.Contains(body, "checkout case") {
		t.Fatal("fresh project shows imported cases:", body)
	}
	if _, body := installGet(fresh, "/api/work-archive"); strings.Contains(body, "GY-8") {
		t.Fatal("fresh project shows imported work:", body)
	}

	// Colliding case IDs and work keys resolve to each project's own records.
	for m, want := range map[*http.ServeMux][2]string{
		upgraded: {"Upgraded checkout case", "Upgraded history"},
		other:    {"Other checkout case", "Other history"},
	} {
		_, cases := installGet(m, "/api/case-archive")
		if !strings.Contains(cases, `"ID":"checkout"`) || !strings.Contains(cases, want[0]) || strings.Count(cases, `"ID"`) != 1 {
			t.Fatalf("wanted only %q: %s", want[0], cases)
		}
		_, work := installGet(m, "/api/work-archive")
		if !strings.Contains(work, want[1]) || strings.Count(work, "GY-8") != 1 {
			t.Fatalf("wanted only %q: %s", want[1], work)
		}
	}
	if _, body := installGet(upgraded, "/api/case-archive"); strings.Contains(body, "Other checkout case") {
		t.Fatal("upgraded project shows another project's case")
	}

	// A misconfigured installation that points at another project's snapshot
	// withholds it rather than mixing histories.
	for _, crossed := range []*http.ServeMux{
		installProject(t, freshMap, upgradedArchive, "/srv/fresh.git"),
		installProject(t, otherMap, upgradedArchive, "/srv/other.git"),
		installProject(t, upgradedMap, upgradedArchive, "/srv/other.git"),
	} {
		for _, url := range []string{"/api/case-archive", "/api/work-archive"} {
			code, body := installGet(crossed, url)
			if code != http.StatusServiceUnavailable || strings.Contains(body, "checkout case") || strings.Contains(body, "GY-8") {
				t.Fatalf("crossed %s: %d %s", url, code, body)
			}
		}
		if code, _ := installGet(crossed, "/product/quality"); code != 200 {
			t.Fatal("withheld archive must keep Quality available", code)
		}
	}
}
