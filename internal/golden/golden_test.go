package golden

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFirstDiff(t *testing.T) {
	for _, tc := range []struct{ want, got, out string }{
		{"a\nb\n", "a\nc\n", "line 2:\n  want: \"b\"\n  got:  \"c\""},
		{"a\n", "a\nb\n", "line 2:\n  want: \"\"\n  got:  \"b\""},
		{"a \n", "a\n", "line 1:\n  want: \"a \"\n  got:  \"a\""},
		{"a\n\n", "a\n", "the end of the file"},
	} {
		if got := firstDiff(tc.want, tc.got); got != tc.out {
			t.Errorf("firstDiff(%q, %q) = %q, want %q", tc.want, tc.got, got, tc.out)
		}
	}
}

func TestCheckMatchesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.yaml")
	if err := os.WriteFile(p, []byte("same\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	Check(t, p, []byte("same\n"))
}
