package main

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
)

func writeVersion(out io.Writer, args []string) error {
	const version = "3.0.0-dev"
	if len(args) == 1 && args[0] == "--json" {
		return json.NewEncoder(out).Encode(map[string]string{
			"version":  version,
			"revision": buildRevision(debug.ReadBuildInfo()),
			"go":       runtime.Version(),
			"os":       runtime.GOOS,
			"arch":     runtime.GOARCH,
		})
	}
	_, err := fmt.Fprintln(out, "Mainworks", version)
	return err
}

func buildRevision(info *debug.BuildInfo, ok bool) string {
	if ok && info != nil {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && setting.Value != "" {
				return setting.Value
			}
		}
	}
	return "unknown"
}
