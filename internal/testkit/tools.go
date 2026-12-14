package testkit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"

	"github.com/alternayte/parley/internal/files"
)

var (
	toolsOnce sync.Once
	tools     files.Tools
	toolsErr  error
)

// ScrubTools returns exiftool and qpdf for scrub tests: from PATH when the host has them, otherwise in a container
// built from the same Debian packages as the parley image, with the temporary directory mounted at the same path.
// The container lives until the test binary exits.
func ScrubTools(t testing.TB) files.Tools {
	t.Helper()
	toolsOnce.Do(func() {
		_, e1 := exec.LookPath("exiftool")
		_, e2 := exec.LookPath("qpdf")
		if e1 == nil && e2 == nil {
			tools = files.DefaultTools()
			return
		}
		tmp := filepath.Clean(os.TempDir())
		real, err := filepath.EvalSymlinks(tmp)
		if err != nil {
			toolsErr = err
			return
		}
		_, here, _, _ := runtime.Caller(0)
		// docker build reads the base image without the credential helper that testcontainers' build path needs.
		if out, err := exec.Command("docker", "build", "-q", "-t", "parley-test-tools:1", filepath.Join(filepath.Dir(here), "tools")).CombinedOutput(); err != nil {
			toolsErr = fmt.Errorf("build the tools image: %v: %s", err, out)
			return
		}
		c, err := testcontainers.GenericContainer(context.Background(), testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: "parley-test-tools:1",
				HostConfigModifier: func(hc *container.HostConfig) {
					hc.Binds = append(hc.Binds, real+":"+tmp)
					if real != tmp {
						hc.Binds = append(hc.Binds, real+":"+real)
					}
				},
			},
			Started: true,
		})
		if err != nil {
			toolsErr = err
			return
		}
		id := c.GetContainerID()
		tools = files.Tools{Exiftool: []string{"docker", "exec", id, "exiftool"}, Qpdf: []string{"docker", "exec", id, "qpdf"}}
	})
	if toolsErr != nil {
		t.Fatalf("scrub tools: %v", toolsErr)
	}
	return tools
}

var execCommand = exec.CommandContext
