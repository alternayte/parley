//go:build ee

package licence

import (
	"os"
	"testing"

	"github.com/alternayte/parley/internal/testkit"
)

// TestMain captures every log line of the package and fails it when a secret appears in one (SCN-CORE-010).
func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }
