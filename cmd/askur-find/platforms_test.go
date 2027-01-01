// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The program builds where the README says it runs, not only where it is tested.
func TestBuildsForTheNamedPlatforms(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles for other systems")
	}
	for _, goos := range []string{"darwin", "linux"} {
		for _, arch := range []string{"amd64", "arm64"} {
			cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
			cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED=0")
			out, err := cmd.CombinedOutput()
			assert.NoError(t, err, "%s/%s: %s", goos, arch, out)
		}
	}
}
