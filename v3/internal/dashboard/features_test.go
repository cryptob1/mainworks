package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProductRoutes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "mainworks.json")
	if err := os.WriteFile(file, []byte(`{"delivery":{"command":"private"},"featureMap":[{"name":"Inbox","url":"/mail","traps":["<script>"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := ProjectFeatures(file)
	if err != nil || strings.Contains(string(body), "<script>") || strings.Contains(string(body), "private") || !strings.Contains(string(body), "/mail") {
		t.Fatal(err, body)
	}
}

func TestProductData(t *testing.T) {
	file := filepath.Join(t.TempDir(), "project.json")
	if err := os.WriteFile(file, []byte(`{"featureMap":[{"name":"</script><script>","workIDs":[17],"command":"private"}],"productArchitecture":[{"name":"Site","dependsOn":["API"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := ProductData(file)
	if err != nil || strings.Contains(string(body), "</script><script>") || strings.Contains(string(body), "private") || !strings.Contains(string(body), `"DependsOn":["API"]`) {
		t.Fatal(err, body)
	}
}

func TestEmptyProductMap(t *testing.T) {
	file := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(file, []byte(`{"featureMap":[],"productArchitecture":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProductData(file); err != nil {
		t.Fatal(err)
	}
}

func TestProductResourceFields(t *testing.T) {
	file := filepath.Join(t.TempDir(), "map.json")
	for _, raw := range []string{"https://alice:private@example.org/a", "//x:private@site", "/demo?key=private", "javascript:private"} {
		if err := os.WriteFile(file, []byte(`{"featureMap":[{"name":"Home","demoURL":"`+raw+`","screenshotURL":"`+raw+`"}]}`), 0600); err != nil {
			t.Fatal(err)
		}
		body, err := ProductData(file)
		if err != nil || strings.Contains(string(body), "private") {
			t.Fatal(err, "resource leaked")
		}
	}
	if err := os.WriteFile(file, []byte(`{"featureMap":[{"name":"Home"}],"productArchitecture":[{}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if body, err := ProjectFeatures(file); err != nil || !strings.Contains(string(body), "Home") {
		t.Fatal(err, body)
	}
}

func TestIncompleteRoute(t *testing.T) {
	if got := routeLabel("/search?tab=all", nil); got != "/search · Query withheld" {
		t.Fatal(got)
	}
}

func TestProductArchiveKeys(t *testing.T) {
	file := filepath.Join(t.TempDir(), "map.json")
	if err := os.WriteFile(file, []byte(`{"featureMap":[{"name":"Inbox","archiveKeys":["GY-8","GY-12"]},{"name":"Plain"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := ProductData(file)
	if err != nil || !strings.Contains(string(body), `"ArchiveKeys":["GY-8","GY-12"]`) {
		t.Fatal(err, body)
	}
	for _, key := range []string{"8", "gy-8", "GY-8 ", "GY-", "</script>"} {
		if err := os.WriteFile(file, []byte(`{"featureMap":[{"name":"Inbox","archiveKeys":["`+key+`"]}]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ProductData(file); err == nil {
			t.Fatal("accepted archive key", key)
		}
	}
}

func TestProductFlows(t *testing.T) {
	file := filepath.Join(t.TempDir(), "flows.json")
	write := func(features string) {
		if err := os.WriteFile(file, []byte(`{"featureMap":[`+features+`]}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"name":"Billing","workIDs":[7],"flows":[{"name":"Pay </script><script>","steps":["Open billing","Pay"],"expected":"Receipt shown","proofs":["receipt","receipt-email"],"command":"private"}]},{"name":"Plain"}`)
	body, err := ProductData(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"Steps":["Open billing","Pay"]`, `"Proofs":["receipt","receipt-email"]`, `"Expected":"Receipt shown"`, `"Flows":null`} {
		if !strings.Contains(string(body), want) {
			t.Fatal("missing", want, body)
		}
	}
	if strings.Contains(string(body), "</script><script>") || strings.Contains(string(body), "private") {
		t.Fatal("flow leaked", body)
	}
	for _, flows := range []string{
		`{"name":""}`,
		`{"name":"Pay"},{"name":"Pay"}`,
		`{"name":"Pay","steps":[" "]}`,
		`{"name":"Pay","proofs":[""]}`,
		`{"name":"Pay","proofs":["receipt "]}`,
		`{"name":"Pay","proofs":["dashboard-http"]}`,
		`{"name":"Pay","proofs":["e2e:served-head"]}`,
	} {
		write(`{"name":"Billing","flows":[` + flows + `]}`)
		if _, err := ProductData(file); err == nil {
			t.Fatal("accepted flow", flows)
		}
	}
	write(`{"name":"Billing","flows":[{"name":"Pay"}]}`)
	if _, err := ProductData(file); err != nil {
		t.Fatal("rejected a flow without proofs", err)
	}
}
