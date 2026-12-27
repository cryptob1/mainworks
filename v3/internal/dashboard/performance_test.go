package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/targets"
)

func readPerformanceMap(t *testing.T, body string) (productMap, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "map.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return readProduct(path)
}

func servePerformance(t *testing.T, c *performanceConfig) performanceConfig {
	t.Helper()
	m := http.NewServeMux()
	if err := registerPerformance(m, c); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/performance-config", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("status %d, content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got performanceConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPerformanceConfig(t *testing.T) {
	config, err := readPerformanceMap(t, `{"performance":{"targets":{"mergedPerHour":10,"firstPassRate":0.9,"retriesPerItem":0.2,"claimToLiveMinutes":15,"attentionRate":0.05},"benchmarkGoals":["Roots benchmark"],"benchmarkWorkIDs":[9]}}`)
	if err != nil {
		t.Fatal(err)
	}
	got := servePerformance(t, config.Performance)
	tg := got.Targets
	if tg.MergedPerHour == nil || *tg.MergedPerHour != 10 || tg.FirstPassRate == nil || *tg.FirstPassRate != 0.9 ||
		tg.RetriesPerItem == nil || *tg.RetriesPerItem != 0.2 || tg.ClaimToLiveMinutes == nil || *tg.ClaimToLiveMinutes != 15 ||
		tg.AttentionRate == nil || *tg.AttentionRate != 0.05 {
		t.Fatalf("targets %+v", tg)
	}
	// An unset goal stays unset rather than reading as zero.
	if tg.LivePerHour != nil {
		t.Fatal("unset goal published")
	}
	if len(got.BenchmarkGoals) != 1 || got.BenchmarkGoals[0] != "Roots benchmark" || len(got.BenchmarkWorkIDs) != 1 || got.BenchmarkWorkIDs[0] != 9 {
		t.Fatalf("benchmark labels %+v %+v", got.BenchmarkGoals, got.BenchmarkWorkIDs)
	}
	page, err := config.html()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(page), "Roots benchmark") || strings.Contains(string(page), "mergedPerHour") {
		t.Fatal("performance settings copied into the product map")
	}
	empty := servePerformance(t, nil)
	if empty.Targets.MergedPerHour != nil || len(empty.BenchmarkGoals) != 0 || len(empty.BenchmarkWorkIDs) != 0 {
		t.Fatalf("unconfigured project published goals: %+v", empty)
	}
}

func TestPerformanceConfigRejectsInvalidGoals(t *testing.T) {
	for _, body := range []string{
		`{"performance":{"targets":{"firstPassRate":1.5}}}`,
		`{"performance":{"targets":{"attentionRate":1.5}}}`,
		`{"performance":{"targets":{"retriesPerItem":-1}}}`,
		`{"performance":{"targets":{"claimToLiveMinutes":-15}}}`,
		`{"performance":{"benchmarkGoals":[" "]}}`,
		`{"performance":{"benchmarkWorkIDs":[0]}}`,
	} {
		if _, err := readPerformanceMap(t, body); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

// The Lead targets read the same performance.targets as the Performance
// page: the same names, units and accepted values.
func TestPerformanceTargetsMatchLeadTargets(t *testing.T) {
	body := `{"performance":{"targets":{"mergedPerHour":6,"livePerHour":5,"firstPassRate":0.8,"retriesPerItem":0.3,"claimToLiveMinutes":20,"attentionRate":0.1}}}`
	config, err := readPerformanceMap(t, body)
	if err != nil {
		t.Fatal(err)
	}
	lead, err := targets.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	tg := config.Performance.Targets
	for name, pair := range map[string][2]float64{
		"mergedPerHour":      {*tg.MergedPerHour, lead.MergedPerHour},
		"livePerHour":        {*tg.LivePerHour, lead.LivePerHour},
		"firstPassRate":      {*tg.FirstPassRate, lead.FirstPassRate},
		"retriesPerItem":     {*tg.RetriesPerItem, lead.MaxRetriesPerItem},
		"claimToLiveMinutes": {*tg.ClaimToLiveMinutes, lead.MaxMedianClaimToLiveMinutes},
		"attentionRate":      {*tg.AttentionRate, lead.MaxAttentionRate},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: dashboard %g, Lead %g", name, pair[0], pair[1])
		}
	}
	for _, bad := range []string{
		`{"performance":{"targets":{"firstPassRate":1.5}}}`,
		`{"performance":{"targets":{"attentionRate":1.5}}}`,
		`{"performance":{"targets":{"retriesPerItem":-1}}}`,
		`{"performance":{"targets":{"mergedPerHour":-1}}}`,
	} {
		if _, err := readPerformanceMap(t, bad); err == nil {
			t.Errorf("dashboard accepted %s", bad)
		}
		if _, err := targets.Parse([]byte(bad)); err == nil {
			t.Errorf("Lead accepted %s", bad)
		}
	}
}
