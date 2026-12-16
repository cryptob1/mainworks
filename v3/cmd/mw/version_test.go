package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"runtime"
	"runtime/debug"
	"testing"
)

func TestVersionOutput(t *testing.T) {
	var out bytes.Buffer
	if err := writeVersion(&out, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Mainworks 3.0.0-dev\n" {
		t.Fatalf("unexpected plain output %q", got)
	}

	out.Reset()
	if err := writeVersion(&out, []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"version":  "3.0.0-dev",
		"revision": buildRevision(debug.ReadBuildInfo()),
		"go":       runtime.Version(),
		"os":       runtime.GOOS,
		"arch":     runtime.GOARCH,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestBuildRevision(t *testing.T) {
	const revision = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"known", &debug.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: revision},
		}}, revision},
		{"missing", &debug.BuildInfo{}, "unknown"},
		{"empty", &debug.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs.revision"},
		}}, "unknown"},
		{"unavailable", nil, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildRevision(tc.info, tc.info != nil); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
