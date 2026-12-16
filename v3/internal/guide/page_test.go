package guide

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestRegister(t *testing.T) {
	rows := register()
	if len(rows) != 20 {
		t.Fatal(len(rows))
	}
	for i, r := range rows {
		if r.ID != strconv.Itoa(i+1) || r.Decision == "" || r.Check == "" || r.Scope == "" {
			t.Fatal(r)
		}
	}
	for _, path := range []string{"/help", "/map", "/architecture"} {
		w := httptest.NewRecorder()
		Page(w, httptest.NewRequest("GET", path, nil))
		if !strings.Contains(w.Body.String(), "</html>") {
			t.Fatal("incomplete page", path)
		}
	}
}
