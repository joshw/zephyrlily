package deploy

import (
	"fmt"
	"os"
	"testing"
)

// TestMain runs the tests from a scratch working directory. Run writes to a
// relative directory ("zlily-deploy") unless told otherwise, and go test
// starts in the package's source directory, so any path that falls back to
// that default (a bug, or a mutation-testing mutant) would otherwise write
// into the source tree.
func TestMain(m *testing.M) {
	os.Exit(runInScratchDir(m))
}

func runInScratchDir(m *testing.M) int {
	dir, err := os.MkdirTemp("", "deploy-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "deploy tests: no scratch dir:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Chdir(dir); err != nil {
		fmt.Fprintln(os.Stderr, "deploy tests: cannot enter scratch dir:", err)
		return 1
	}
	return m.Run()
}
