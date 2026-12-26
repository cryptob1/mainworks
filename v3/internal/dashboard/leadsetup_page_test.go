package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Lead page carries the compact setup line: both states, the
// configured-is-not-running explanation, the pool note and hints under
// details, without embedding paths or commands. Real rendering at phone and
// desktop widths is covered by tests/lead-setup.cjs.
func TestLeadSetupPageScript(t *testing.T) {
	m := http.NewServeMux()
	Register(m, "")
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/lead", nil))
	html := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, want := range []string{
		`id="lead-setup"`,
		"/api/settings",
		"leadSetupLine",
		"configured does not mean a planner is running or healthy",
		"builder and reviewer pools do not attach a planner",
		"On-demand goals",
		"Stalled work",
		"Setup hints",
		"absolute trusted executable",
		"LeadFollowUp",
		"MW_PLANNER",
		"no paths, commands, tokens, goal content or secrets",
	} {
		if !strings.Contains(html, want) {
			t.Fatal("Lead page is missing:", want)
		}
	}
	for _, banned := range []string{"MW_PLANNER=", "mw lead-setup -planner", "api/settings?"} {
		if strings.Contains(html, banned) {
			t.Fatal("Lead setup line must not embed paths or commands:", banned)
		}
	}
	// The existing operator wiring and delivery views stay in place.
	if !strings.Contains(html, "if(page==='lead'||page==='product/guide')enableOperator().catch(()=>{})") {
		t.Fatal("operator controls wiring changed")
	}
}

// The setup line loads only on the Lead page and reads only the settings
// endpoint, which never invokes an adapter.
func TestLeadSetupLoadsOnlyOnLead(t *testing.T) {
	html := string(reports)
	if !strings.Contains(html, "if(page!=='lead')return") {
		t.Fatal("loadLeadSetup must bail out on other pages")
	}
	if !strings.Contains(html, "if(page==='lead')loadLeadSetup()") {
		t.Fatal("loadLeadSetup must be started on the Lead page only")
	}
	if n := strings.Count(html, "loadLeadSetup()"); n != 2 {
		t.Fatal("loadLeadSetup must be defined once and started once, got", n)
	}
	if strings.Contains(html, "method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(setup") {
		t.Fatal("setup line must be read-only")
	}
}
