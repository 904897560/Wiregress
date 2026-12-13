package version

import "testing"

func TestString(t *testing.T) {
	oldV, oldC := Version, Commit
	t.Cleanup(func() { Version, Commit = oldV, oldC })

	tests := []struct{ v, c, want string }{
		{"0.1.0", "abc1234", "0.1.0 (abc1234)"},
		{"0.1.0", "", "0.1.0"},
		{"dev", "", "dev"},
		{"dev", "abc1234", "dev (abc1234)"},
	}
	for _, tt := range tests {
		Version, Commit = tt.v, tt.c
		if got := String(); got != tt.want {
			t.Errorf("Version=%q Commit=%q: String() = %q, 期望 %q", tt.v, tt.c, got, tt.want)
		}
	}
}
