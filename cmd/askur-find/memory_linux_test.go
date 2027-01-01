// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tree built to be expensive does not take more than about 1 GB, measured on
// the real program. ASKUR_FIND_TEST_BINARY measures another one.
func TestHostileTreesStayBelowOneGigabyte(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the program and hostile trees")
	}
	bin := os.Getenv("ASKUR_FIND_TEST_BINARY")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "askur-find")
		out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
		require.NoError(t, err, string(out))
	}
	const mb = 1 << 20
	join := func(n int, part func(int) string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(part(i))
		}
		return b.String()
	}
	long := strings.Repeat("a+", mb/2-40) + "a\n"
	trees := map[string]struct {
		files int
		file  func(i int) (string, string)
	}{
		"long expressions": {24, func(i int) (string, string) {
			n := strconv.Itoa(i)
			switch i % 3 {
			case 0:
				return "a" + n + ".ts", "// " + n + "\n" + long
			case 1:
				return "a" + n + ".py", "# " + n + "\n" + long
			}
			return "a" + n + ".go", "package p\nvar x" + n + " = " + long
		}},
		"many names": {4, func(i int) (string, string) {
			n := strconv.Itoa(i)
			return "n" + n + ".ts", "const " + join(60_000, func(j int) string { return "n" + strconv.Itoa(j) + "=" + n + "," }) + "z=1;\n"
		}},
		"large text": {400, func(i int) (string, string) {
			n := strconv.Itoa(i)
			return "t" + n + ".txt", "needle haystack " + n + "\n" + strings.Repeat(strings.Repeat("x", 200)+"\n", 5000)
		}},
		"copies of one file": {600, func(i int) (string, string) {
			return "c" + strconv.Itoa(i) + ".go", "package p\n" + join(5000, func(j int) string { return "func F" + strconv.Itoa(j) + "() {}\n" })
		}},
	}
	for name, tree := range trees {
		t.Run(name, func(t *testing.T) {
			dir, cache := t.TempDir(), t.TempDir()
			for i := range tree.files {
				p, content := tree.file(i)
				require.NoError(t, os.WriteFile(filepath.Join(dir, p), []byte(content), 0o600))
			}
			for _, args := range [][]string{{"find", "needle"}, {"find", "needle haystack thing"}, {"find", "F7"}, {"map", "."}} {
				cmd := exec.Command(bin, append(args, "--repo", dir)...)
				cmd.Env = append(os.Environ(), "ASKUR_FIND_CACHE_DIR="+cache, "GOMEMLIMIT=")
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%v: %.400s", args, out)
				peak := cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss / 1024
				t.Logf("%v: peak %d MB", args, peak)
				assert.Less(t, peak, int64(1100), "%v: peak MB", args)
			}
		})
	}
}
