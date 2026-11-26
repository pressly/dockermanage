package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pressly/dockermanage"
	"github.com/pressly/dockermanage/internal/dockertesting"
	"github.com/pressly/dockermanage/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newManager(t *testing.T) *dockermanage.Manager {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	dockertesting.Require(t)
	manager, err := dockermanage.New(dockermanage.WithLogger(logger))
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, manager.RemoveAll(context.WithoutCancel(t.Context())))
		assert.NoError(t, manager.Close())
	})
	return manager
}

func startPostgres(t *testing.T, manager *dockermanage.Manager, options ...postgres.StartOption) *postgres.Instance {
	t.Helper()
	// Several PostgreSQL containers start at the same time, so allow more than the 30s default.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	instance, err := postgres.Start(ctx, manager, options...)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, instance.Container().Remove(context.WithoutCancel(t.Context())))
	})
	return instance
}

func TestStartAndConnect(t *testing.T) {
	t.Parallel()

	instance := startPostgres(t, newManager(t))
	require.True(t, strings.HasPrefix(instance.URL(), "postgres://postgres:password1@127.0.0.1:"), instance.URL())
	requireReachable(t, instance)

	// Start must not return before PostgreSQL accepts queries, so the first query must succeed
	// without retries.
	output, exitCode := queryWithURL(t, instance, instance.URL(), "SELECT current_database()")
	require.Equal(t, 0, exitCode, output)
	require.Equal(t, postgres.DefaultDatabase, output)
}

// TestStartRemovesContainerWhenNotReady covers the cleanup in Start after the readiness check fails.
func TestStartRemovesContainerWhenNotReady(t *testing.T) {
	t.Parallel()

	manager := newManager(t)
	// Fail the readiness check once, and end the wait at the same time. This does not depend on
	// how long the image pull and the container start take.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	notReady := errors.New("not ready")
	_, err := postgres.Start(ctx, manager, postgres.WithReadiness(func(context.Context, *dockermanage.Container) error {
		cancel()
		return notReady
	}))
	require.ErrorIs(t, err, notReady)
	containerIDs, err := manager.ListAll(t.Context())
	require.NoError(t, err)
	require.Empty(t, containerIDs)
}

func TestOptionErrors(t *testing.T) {
	t.Parallel()

	// Start applies the options before it uses the manager, so an empty manager is enough.
	tests := map[string]postgres.StartOption{
		"password must not contain a line break": postgres.WithPassword("secret\n"),
		"password must not be empty":             postgres.WithPassword(""),
		"invalid host IP":                        postgres.WithHostIP("localhost"),
		"host port must be in range":             postgres.WithHostPort(70000),
		"readiness function must not be nil":     postgres.WithReadiness(nil),
		"option must not be nil":                 nil,
	}
	for wantErr, option := range tests {
		_, err := postgres.Start(t.Context(), &dockermanage.Manager{}, option)
		require.ErrorContains(t, err, wantErr)
	}
}

func TestStartWithHostIP(t *testing.T) {
	t.Parallel()

	instance := startPostgres(t, newManager(t), postgres.WithHostIP("0.0.0.0"))
	// For a local Docker daemon, an unspecified bind address is reached through the loopback address.
	require.True(t, strings.HasPrefix(instance.URL(), "postgres://postgres:password1@127.0.0.1:"), instance.URL())
	requireReachable(t, instance)
}

func TestStartAndStop(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	instance := startPostgres(t, newManager(t))

	require.NoError(t, instance.Container().Stop(ctx))
	require.NoError(t, instance.Container().Remove(ctx))
	// Remove is safe to call again.
	require.NoError(t, instance.Container().Remove(ctx))
}

func TestManagedLabel(t *testing.T) {
	t.Parallel()

	manager := newManager(t)
	instance := startPostgres(t, manager)

	label, ok := instance.Container().Labels()[dockermanage.ManagedLabelKey]
	require.True(t, ok, "expected managed label to be set")
	require.Equal(t, "postgres", label)

	containerIDs, err := manager.ListAll(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{instance.Container().ID()}, containerIDs)
}

func TestExecPgDump(t *testing.T) {
	t.Parallel()

	instance := startPostgres(t, newManager(t))

	var stdout, stderr bytes.Buffer
	result, err := instance.Container().Exec(
		t.Context(),
		[]string{"pg_dump", "-U", instance.User(), "-d", instance.Database(), "--schema-only"},
		dockermanage.WithStdout(&stdout),
		dockermanage.WithStderr(&stderr),
	)
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode, "stderr: %s", stderr.String())
	require.Contains(t, stdout.String(), "PostgreSQL database dump")
	require.Contains(t, stdout.String(), "PostgreSQL database dump complete")
}

func TestStartWithSpecialPassword(t *testing.T) {
	t.Parallel()

	password := `two words 'quoted' back\slash p@ss:w/rd?#%`
	instance := startPostgres(t, newManager(t), postgres.WithPassword(password))

	output, exitCode := queryWithURL(t, instance, instance.URL(), "SELECT 1")
	require.Equal(t, 0, exitCode, output)
	require.Equal(t, "1", output)

	// The check above must not pass without the right password.
	wrongURL, err := url.Parse(instance.URL())
	require.NoError(t, err)
	wrongURL.User = url.UserPassword(instance.User(), "wrong")
	output, exitCode = queryWithURL(t, instance, wrongURL.String(), "SELECT 1")
	require.NotEqual(t, 0, exitCode, output)
	require.Contains(t, output, "password authentication failed")
}

// requireReachable checks that the PostgreSQL port accepts TCP connections from the host.
func requireReachable(t *testing.T, instance *postgres.Instance) {
	t.Helper()
	addr, err := instance.Container().Addr(postgres.ContainerPort)
	require.NoError(t, err)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

// queryWithURL runs psql inside the container with connURL, so that the test does not need a Go
// PostgreSQL driver. It replaces the host in connURL with the container's own network address:
// PostgreSQL trusts connections from 127.0.0.1 inside the container without a password, so that
// address would not check the user and the password from the URL.
func queryWithURL(t *testing.T, instance *postgres.Instance, connURL, query string) (string, int) {
	t.Helper()
	ctx := t.Context()
	var hostOutput bytes.Buffer
	result, err := instance.Container().Exec(ctx, []string{"hostname", "-i"}, dockermanage.WithStdout(&hostOutput))
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)
	containerIP := strings.Fields(hostOutput.String())[0]

	parsedURL, err := url.Parse(connURL)
	require.NoError(t, err)
	parsedURL.Host = net.JoinHostPort(containerIP, strconv.Itoa(postgres.ContainerPort))

	var output bytes.Buffer
	result, err = instance.Container().Exec(
		ctx,
		[]string{"psql", parsedURL.String(), "--no-psqlrc", "--tuples-only", "--no-align", "--command", query},
		dockermanage.WithStdout(&output),
		dockermanage.WithStderr(&output),
	)
	require.NoError(t, err)
	return strings.TrimSpace(output.String()), result.ExitCode
}

func TestOptionsAreSafeForConcurrentUse(t *testing.T) {
	t.Parallel()

	// Start applies the options before it uses the manager, so an invalid manager is enough to run
	// them. Run with -race.
	options := []postgres.StartOption{
		postgres.WithImage(" postgres:18-alpine "),
		postgres.WithDatabase(" db "),
		postgres.WithUser(" user "),
		postgres.WithLabel(" key ", "value"),
		postgres.WithLabel(" other ", "value"),
		postgres.WithPassword("unused"),
		postgres.WithHostPort(0),
	}
	var waitGroup sync.WaitGroup
	for range 8 {
		waitGroup.Go(func() {
			_, err := postgres.Start(t.Context(), &dockermanage.Manager{}, options...)
			if err == nil || !strings.Contains(err.Error(), "host port must be in range") {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	waitGroup.Wait()
}
