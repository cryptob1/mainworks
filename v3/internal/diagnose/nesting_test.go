package diagnose

import "testing"

// A passing TAP subtest whose own "# Subtest:" line is missing still drops
// every deeper subtest left open inside it, and a passing parent drops a
// failing-looking child line inside it, so neither leaks decorated or JSON
// lines into the evidence. A failing sibling keeps its own YAML and fault.
func TestFailingEvidencePassingParentDropsOpenChildren(t *testing.T) {
	summaries(t, []summaryCase{
		{"passing parent without its start line", runnerHeader + "# Subtest: tests/browser-check-skips-overloaded-host.test.ts\n" +
			"        # Subtest: decodes lanes\n        json: cannot unmarshal number 2.5 into Go struct field .Lanes of type int\n" +
			"        ✖ decorated noise (1ms)\n    ok 1 - passing parent\n" +
			"    # Subtest: skips an overloaded host\n    not ok 2 - skips an overloaded host\n      ---\n" +
			"      error: 'bwrap: Creating new namespace failed: nesting depth exceeded (ENOSPC)'\n      ...\n    1..2\n" +
			"not ok 7 - tests/browser-check-skips-overloaded-host.test.ts\n", infraSentence,
			[]string{"Diagnosis: infrastructure failure\n", "Infrastructure: the sandbox could not create a user namespace",
				"Failing test: tests/browser-check-skips-overloaded-host.test.ts\n"},
			[]string{"response format", "decorated", "decodes lanes", "ENOSPC"}},
		{"passing parent around a failing-looking child line", runnerHeader + "# Subtest: tests/e2e-hard-math-smoke-pinned.test.ts\n" +
			"    # Subtest: parent\n        # Subtest: child\n        unexpected end of JSON input\n        ok 1 - child\n" +
			"        not ok 2 - fake nested noise\n    ok 1 - parent\n" +
			"    # Subtest: installs the oracle\n    not ok 2 - installs the oracle\n      ---\n      error: 'getaddrinfo EAI_AGAIN files.pythonhosted.org'\n      ...\n" +
			"not ok 4 - tests/e2e-hard-math-smoke-pinned.test.ts\n", infraSentence,
			[]string{"Diagnosis: infrastructure failure\n", "Infrastructure: the host could not resolve or reach a network service"},
			[]string{"response format", "fake nested", "pythonhosted", "EAI_AGAIN"}},
	})
}
