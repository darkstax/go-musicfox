package version

import "testing"

// TestCompareVersionForkSuffix pins the behaviour the forked release number
// relies on: a trailing suffix such as "-taskbarlyrics" must not make the fork
// look older-or-newer than the matching upstream tag.
//   - upstream v5.1.1 vs local v5.1.1-taskbarlyrics -> no update available
//   - upstream v5.1.2 vs local v5.1.1-taskbarlyrics -> update available
func TestCompareVersionForkSuffix(t *testing.T) {
	tests := []struct {
		name  string
		v1    string
		v2    string
		equal bool
		want  bool
	}{
		{name: "same upstream tag is not an update", v1: "5.1.1", v2: "5.1.1-taskbarlyrics", want: false},
		{name: "newer upstream patch is an update", v1: "5.1.2", v2: "5.1.1-taskbarlyrics", want: true},
		{name: "newer upstream minor is an update", v1: "5.2.0", v2: "5.1.1-taskbarlyrics", want: true},
		{name: "older upstream tag is not an update", v1: "5.1.0", v2: "5.1.1-taskbarlyrics", want: false},
		{name: "fork build is newer than previous release (changelog)", v1: "5.1.1-taskbarlyrics", v2: "5.1.0", want: true},
		{name: "fork build equals itself when equal requested", v1: "5.1.1-taskbarlyrics", v2: "5.1.1-taskbarlyrics", equal: true, want: true},
		{name: "fork build differs from itself when equal not requested", v1: "5.1.1-taskbarlyrics", v2: "5.1.1-taskbarlyrics", want: false},
		{name: "storage version matters (extinfo refresh)", v1: "5.1.0", v2: "5.1.1-taskbarlyrics", equal: true, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CompareVersion(tt.v1, tt.v2, tt.equal); got != tt.want {
				t.Fatalf("CompareVersion(%q, %q, %v) = %v, want %v", tt.v1, tt.v2, tt.equal, got, tt.want)
			}
		})
	}
}
