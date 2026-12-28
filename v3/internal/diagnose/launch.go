package diagnose

// Fixed launch reason codes for Builder and Code Reviewer launchers. A
// trusted adapter that stops before its first model request on explicit
// evidence writes exactly one code to MW_LAUNCH_CODE. Only these exact codes
// are accepted and only from that structured value, never from raw output.
// Unknown stays unknown.
const (
	LaunchAvailability   = "availability"
	LaunchSignin         = "signin"
	LaunchQuota          = "quota"
	LaunchInfrastructure = "infrastructure"
	LaunchRuntimeMissing = "runtime_missing"
)

// LaunchCodeLimit bounds the code file the Coordinator reads.
const LaunchCodeLimit = 128

// LaunchCodes lists the accepted codes in a fixed order.
var LaunchCodes = []string{LaunchAvailability, LaunchSignin, LaunchQuota, LaunchInfrastructure, LaunchRuntimeMissing}

// LaunchSentences maps each code to the one fixed sentence recorded for it.
var LaunchSentences = map[string]string{
	LaunchAvailability:   "Launch failed before any model request: the account was not available.",
	LaunchSignin:         "Launch failed before any model request: the account needed a fresh sign-in.",
	LaunchQuota:          "Launch failed before any model request: the provider reported the account over its quota.",
	LaunchInfrastructure: "Launch failed before any model request: the provider reported an infrastructure failure.",
	LaunchRuntimeMissing: "Launch failed before any model request: the configured agent runtime was not installed on this host.",
}

var launchStages = map[string]string{"Builder": "Building", "Code Reviewer": "Code review"}

// ValidLaunchCode reports whether code is one of the exact accepted codes.
func ValidLaunchCode(code string) bool {
	_, ok := LaunchSentences[code]
	return ok
}

// LaunchSentence returns the fixed sentence for an exact code, else empty.
func LaunchSentence(code string) string { return LaunchSentences[code] }

// LaunchVerdict is the public summary of a launch-classified retry: the
// fixed sentence, the stage and the no-verdict outcome. Empty for anything
// else, so the ordinary summary applies.
func LaunchVerdict(actor, code string) string {
	sentence := LaunchSentence(code)
	if sentence == "" {
		return ""
	}
	stage := launchStages[actor]
	if stage == "" {
		stage = "This step"
	}
	return sentence + " " + stage + " stopped before reaching a verdict. Mainworks will run it again within the retry limit."
}
