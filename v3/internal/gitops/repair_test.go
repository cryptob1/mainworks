package gitops

import "testing"

// Only the closing marker naming the prior submission counts as an
// unresolved repair conflict, never a documented example.
func TestHasRepairMarkers(t *testing.T) {
	prior := "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		data string
		want bool
	}{
		{"<<<<<<< HEAD\nmain\n=======\nprior\n>>>>>>> " + prior + "\n", true},
		{"<<<<<<< HEAD\r\nmain\r\n=======\r\nprior\r\n>>>>>>> " + prior + "\r\n", true},
		{"Example:\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> feature\n", false},
		{"resolved\n", false},
	} {
		if got := hasRepairMarkers(tc.data, prior); got != tc.want {
			t.Errorf("hasRepairMarkers(%q) = %v, want %v", tc.data, got, tc.want)
		}
	}
}
