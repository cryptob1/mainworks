package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

const pipelineTag = `<script defer src="/pipeline.js"></script>`

// The top bar pipeline ships on every dashboard page and reads the page's
// own state refresh where there is one, so it adds no polling there.
func TestPipelineStrip(t *testing.T) {
	m := http.NewServeMux()
	Register(m, "")
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/pipeline.js", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") || !bytes.Contains(rec.Body.Bytes(), []byte("mw:state")) {
		t.Fatal(rec.Code, "pipeline.js unavailable")
	}
	for name, page := range map[string][]byte{"reports": reports, "factory": factory} {
		head, _, _ := bytes.Cut(page, []byte("</head>"))
		if !bytes.Contains(head, []byte(pipelineTag)) {
			t.Fatal(name, "misses the pipeline strip")
		}
		if !bytes.Contains(page, []byte("shareState(")) || !bytes.Contains(page, []byte("window.mwStateFeed=true")) {
			t.Fatal(name, "must feed the strip from its own refresh")
		}
	}
	if !bytes.Contains(dispatch, []byte("function shareState(")) || !bytes.Contains(pipelineScript, []byte("window.mwStateFeed")) {
		t.Fatal("pages that refresh state must feed the strip instead of a second poll")
	}
	if !bytes.Contains(agentsScript, []byte(`script[src="/pipeline.js"]`)) {
		t.Fatal("agents.js must mount the strip on pages without it")
	}
}

// Every route the shared dashboard serves with the top bar links the strip
// in its head, so no page depends on another script to show it. Pages
// outside this package (/help, /map, /architecture) are covered in guide.
// The archive listener is a private, isolated V2 snapshot with no live
// state, no Factory and no dashboard assets, so it carries no strip.
func TestPipelineOnEveryPage(t *testing.T) {
	m := http.NewServeMux()
	Register(m, "")
	m.HandleFunc("GET /factory", Factory)
	m.HandleFunc("GET /", Page)
	for _, path := range []string{"/", "/?work=1", "/overview", "/performance", "/lead", "/product", "/product/architecture", "/product/quality", "/product/guide", "/releases", "/factory", "/factory?tab=work", "/factory?tab=machines", "/factory?tab=agents", "/factory?tab=settings"} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		body := rec.Body.Bytes()
		head, rest, ok := bytes.Cut(body, []byte("</head>"))
		if rec.Code != http.StatusOK || !ok || !bytes.Contains(head, []byte(pipelineTag)) || !bytes.Contains(head, []byte(`src="/agents.js"`)) || !bytes.Contains(rest, []byte("<header>")) {
			t.Errorf("%s: status %d, the top bar or its pipeline strip is missing", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	Archive("")(rec, httptest.NewRequest("GET", "/pipeline.js", nil))
	if rec.Code != http.StatusNotFound || bytes.Contains(archivePage, []byte("/pipeline.js")) {
		t.Fatal("the private archive listener serves no live state, so it carries no strip")
	}
}

// The strip's own read is the exact compact request Factory Delivery makes,
// and the ledger state it returns carries every key the strip counts with.
func TestPipelineReadsFactoryPayload(t *testing.T) {
	if !bytes.Contains(factory, []byte("const full='/api/state',compact=full+'?overview'")) || !bytes.Contains(pipelineScript, []byte("fetch('/api/state?overview'")) {
		t.Fatal("the strip must read the compact state Factory Delivery reads")
	}
	state := jsonFields(reflect.TypeOf(ledger.State{}))
	want := map[string][]string{"": {"work", "queue", "qa_enabled"}, "work": {"id", "stage", "owner", "expires", "attention", "failures", "retries", "recoveries", "conflicts"}, "queue": {"work_id", "reason"}}
	for group, keys := range want {
		fields := state
		if group != "" {
			fields = jsonFields(state[group])
		}
		for _, key := range keys {
			if _, ok := fields[key]; !ok {
				t.Errorf("state %s lacks %q, which the pipeline strip counts with", group, key)
			}
		}
	}
}

// jsonFields names the JSON keys of a struct, through pointers, slices and
// embedded structs.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	if t == nil {
		return out
	}
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return out
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" {
			for k, v := range jsonFields(f.Type) {
				out[k] = v
			}
			continue
		}
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = f.Type
	}
	return out
}

// The strip groups and holds work exactly as Factory Delivery and the
// ledger do: queued and verifying share the Testing dial, and parking
// follows Work.Parked, never a threshold of its own.
func TestPipelineMatchesFactory(t *testing.T) {
	rule, err := os.ReadFile("../ledger/dispatch.go")
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct{ name, src, want string }{
		{"factory dial", string(factory), "dialStage=s=>s==='queued'||s==='verifying'?'testing':s"},
		{"strip dial", string(pipelineScript), "const dial=s=>s==='queued'||s==='verifying'?'testing':s"},
		{"factory stages", string(factory), "const stages={ready:'Ready',building:'Building',testing:'Testing',review:'Review',validation:'Validation',approved:'Approved',merged:'Merged',released:'Released'}"},
		{"dispatch park rule", string(dispatch), "['failures','retries','recoveries','conflicts'].filter(k=>w[k]>=3)"},
		{"strip park rule", string(pipelineScript), "['failures','retries','recoveries','conflicts'].some(k=>w[k]>=3)"},
		{"ledger park rule", string(rule), "max(w.Failures, w.Retries, w.Recoveries, w.Conflicts) >= 3"},
	}
	for _, c := range checks {
		if !strings.Contains(c.src, c.want) {
			t.Errorf("%s: missing %q", c.name, c.want)
		}
	}
	// Stage order matches the Factory dials.
	at := -1
	for _, s := range []string{"ready", "building", "testing", "review", "validation", "approved", "merged", "released"} {
		i := strings.Index(string(pipelineScript), "['"+s+"','")
		if i <= at {
			t.Fatalf("stage %s out of Factory order", s)
		}
		at = i
	}
}
