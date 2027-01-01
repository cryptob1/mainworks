//go:build leadviewformat2

// Package leadview format 2. This file exists only so the upgrade tests can
// build a genuine newer mw binary (go build -tags leadviewformat2) whose
// snapshot layout is version 2, and prove the real older-binary-to-newer-
// binary and downgrade paths against it. Production builds never set the tag
// and keep Format = 1.
package leadview

func init() { Format = 2 }
