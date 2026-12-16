// Package golden compares rendered output with checked-in files under
// testdata/golden. Tests only; run them with -update to rewrite the files
// after an intended change.
package golden

import (
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files from the current output")

// Check fails t when got differs from the file at path, reporting the first
// differing line. With -update it writes got to path instead.
func Check(t testing.TB, path string, got []byte) {
	t.Helper()
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (create it by re-running the test with -update)", err)
	}
	if string(got) != string(want) {
		t.Errorf("%s changed at %s\n(re-run with -update if the change is intended)", path, firstDiff(string(want), string(got)))
	}
}

// firstDiff describes the first line where want and got differ. It quotes
// both lines, so a difference in whitespace shows.
func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return "line " + strconv.Itoa(i+1) + ":\n  want: " + strconv.Quote(wl) + "\n  got:  " + strconv.Quote(gl)
		}
	}
	return "the end of the file"
}
