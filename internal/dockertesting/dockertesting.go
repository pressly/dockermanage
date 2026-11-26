// Package dockertesting skips tests that need Docker when Docker is not reachable.
package dockertesting

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

var pingDocker = sync.OnceValue(func() error {
	dockerClient, err := client.New(client.FromEnv)
	if err != nil {
		return err
	}
	defer dockerClient.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = dockerClient.Ping(ctx, client.PingOptions{})
	return err
})

// Require skips the test if Docker is not reachable. In CI (the CI environment variable is set),
// it fails the test instead, so that a broken Docker setup does not hide test failures.
func Require(t testing.TB) {
	t.Helper()
	err := pingDocker()
	if err == nil {
		return
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("docker is not reachable: %v", err)
	}
	t.Skipf("docker is not reachable: %v", err)
}
