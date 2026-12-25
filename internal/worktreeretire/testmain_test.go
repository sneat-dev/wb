package worktreeretire

import (
	"os"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
)

// TestMain keeps the machine's agent identity, go.work, Git configuration and
// symlinked temporary directory out of this package's tests.
func TestMain(m *testing.M) {
	testenv.IsolateProcess()
	os.Exit(m.Run())
}
