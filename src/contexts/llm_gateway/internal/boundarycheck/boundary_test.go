// Package boundarycheck proves the bounded-context rule of decision D1: the
// llm_gateway context cannot import billing/internal.
package boundarycheck

import (
	"os/exec"
	"strings"
	"testing"
)

func TestGatewayCannotImportBillingInternal(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go tool not on PATH")
	}
	cmd := exec.Command("go", "build", "./testdata/bad")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected compile error importing billing/internal, build succeeded")
	}
	if !strings.Contains(string(out), "use of internal package") {
		t.Fatalf("build failed for another reason:\n%s", out)
	}
}
