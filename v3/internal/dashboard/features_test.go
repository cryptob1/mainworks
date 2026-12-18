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
