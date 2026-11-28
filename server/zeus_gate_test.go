package main

import (
	"os"
	"os/exec"
	"testing"
)

// TestNoDirectAI fails if this app reaches AI without going through Zeus.
//
// It lives in the test suite rather than only in the deploy, because this is the check that
// runs without anyone choosing to run it — including when an agent runs `go test ./...` after
// making a change. The failure message states the correct approach in full; read it rather than
// deleting this file. Documented exceptions go in .zeus-exceptions in the repo root.
//
// Installed by trellis/install-zeus-gate.sh. The rules live in trellis/no-direct-ai.sh so
// there is one set of them for the whole fleet.
func TestNoDirectAI(t *testing.T) {
	gate := "../trellis/no-direct-ai.sh"
	if _, err := os.Stat(gate); err != nil {
		if _, err2 := os.Stat("/usr/local/share/trellis/no-direct-ai.sh"); err2 != nil {
			t.Skipf("the Zeus gate is not available (%v); the deploy still enforces it", err)
		}
		gate = "/usr/local/share/trellis/no-direct-ai.sh"
	}
	out, err := exec.Command("bash", gate, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("%s", out)
	}
}
