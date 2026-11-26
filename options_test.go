package dockermanage

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/jsonstream"
	"github.com/stretchr/testify/require"
)

func TestWithHostIPRejectsHostname(t *testing.T) {
	t.Parallel()

	// A hostname used to pass validation and then panic in Start.
	err := WithHostIP("localhost").apply(defaultConfig())
	require.ErrorContains(t, err, "invalid host IP")
}

func TestDefaultPullProgressIsDiscarded(t *testing.T) {
	t.Parallel()

	require.Equal(t, io.Discard, defaultConfig().pullProgress)
}

func TestWithPortIsRepeatable(t *testing.T) {
	t.Parallel()

	cfg := defaultConfig()
	require.NoError(t, WithPort(9000).apply(cfg))
	require.NoError(t, WithPortBinding(8123, 18123).apply(cfg))
	require.Equal(t, map[int]int{9000: 0, 8123: 18123}, cfg.ports)
	require.Error(t, WithPort(0).apply(cfg))
	require.Error(t, WithPortBinding(5432, 70000).apply(cfg))
}

func TestWithEnv(t *testing.T) {
	t.Parallel()

	cfg := defaultConfig()
	require.NoError(t, WithEnv(" A ", "1").apply(cfg))
	require.NoError(t, WithEnv("B", "").apply(cfg))
	require.Equal(t, []string{"A=1", "B="}, cfg.envVars)
	require.Error(t, WithEnv(" ", "1").apply(cfg))
	require.Error(t, WithEnv("A=B", "1").apply(cfg))
}

func TestWithEnvForExec(t *testing.T) {
	t.Parallel()

	cfg := &execConfig{}
	require.NoError(t, WithEnv(" A ", "1").applyExec(cfg))
	require.Equal(t, []string{"A=1"}, cfg.envVars)
	require.Error(t, WithEnv("A=B", "1").applyExec(cfg))
}

func TestWithStdoutAndStderr(t *testing.T) {
	t.Parallel()

	var stdout, stderr strings.Builder
	cfg := &execConfig{stdout: io.Discard, stderr: io.Discard}
	require.NoError(t, WithStdout(&stdout).applyExec(cfg))
	require.NoError(t, WithStderr(&stderr).applyExec(cfg))
	require.Same(t, &stdout, cfg.stdout)
	require.Same(t, &stderr, cfg.stderr)

	require.Error(t, WithStdout(nil).applyExec(cfg))
	require.Error(t, WithStderr(nil).applyExec(cfg))
}

func TestNilArgumentsAreErrors(t *testing.T) {
	t.Parallel()

	require.Error(t, WithLogger(nil).applyManager(&managerConfig{}))
	require.Error(t, WithClient(nil).applyManager(&managerConfig{}))
	require.Error(t, WithPullProgress(nil).apply(defaultConfig()))
	require.Error(t, WithStdout(nil).applyExec(&execConfig{}))
	require.Error(t, WithStderr(nil).applyExec(&execConfig{}))
}

func TestNilOptionsAreErrors(t *testing.T) {
	t.Parallel()

	_, err := New(nil)
	require.ErrorContains(t, err, "option must not be nil")
	_, err = (&Manager{}).Start(t.Context(), "image", nil)
	require.ErrorContains(t, err, "option must not be nil")
	_, err = newTestContainer().Exec(t.Context(), []string{"true"}, nil)
	require.ErrorContains(t, err, "option must not be nil")
	err = newTestContainer().WaitReady(t.Context(), func(context.Context, *Container) error { return nil }, nil)
	require.ErrorContains(t, err, "option must not be nil")
}

func TestWithCmd(t *testing.T) {
	t.Parallel()

	cmd := []string{"sleep", "infinity"}
	option := WithCmd(cmd...)
	cmd[0] = "changed"
	cfg := defaultConfig()
	require.NoError(t, option.apply(cfg))
	require.Equal(t, []string{"sleep", "infinity"}, cfg.cmd)
	require.Error(t, WithCmd().apply(defaultConfig()))
}

func TestWithStopTimeout(t *testing.T) {
	t.Parallel()

	tests := map[time.Duration]int{
		0:                       0,
		time.Second:             1,
		1500 * time.Millisecond: 2,
		time.Millisecond:        1,
	}
	for timeout, wantSeconds := range tests {
		cfg := defaultConfig()
		require.NoError(t, WithStopTimeout(timeout).apply(cfg))
		require.NotNil(t, cfg.stopTimeout)
		require.Equal(t, wantSeconds, *cfg.stopTimeout, timeout)
	}
	require.Nil(t, defaultConfig().stopTimeout)
	require.Error(t, WithStopTimeout(-time.Second).apply(defaultConfig()))
}

func TestWithEntrypoint(t *testing.T) {
	t.Parallel()

	entrypoint := []string{"sleep"}
	option := WithEntrypoint(entrypoint...)
	entrypoint[0] = "changed"
	cfg := defaultConfig()
	require.NoError(t, option.apply(cfg))
	require.Equal(t, []string{"sleep"}, cfg.entrypoint)
	require.Error(t, WithEntrypoint().apply(defaultConfig()))
}

// TestSharedOptionsAreSafeForConcurrentUse runs with -race. Options used to write to their captured
// arguments each time they were applied.
func TestSharedOptionsAreSafeForConcurrentUse(t *testing.T) {
	t.Parallel()

	options := []StartOption{
		WithName(" name "),
		WithCmd("sleep", "infinity"),
		WithEntrypoint("sh", "-c"),
		WithEnv(" KEY ", "value"),
		WithLabel(" label ", "value"),
		WithLabel(" other ", "value"),
		WithHostIP(" 0.0.0.0 "),
		WithPort(5432),
		WithPullProgress(io.Discard),
	}
	var waitGroup sync.WaitGroup
	for range 8 {
		waitGroup.Go(func() {
			cfg := defaultConfig()
			for _, option := range options {
				if err := option.apply(cfg); err != nil {
					t.Error(err)
				}
			}
			if cfg.name != "name" || cfg.labels["label"] != "value" || cfg.labels["other"] != "value" {
				t.Errorf("unexpected config: %+v", cfg)
			}
		})
	}
	waitGroup.Wait()
}

func TestConnectHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		bindIP     string
		remoteHost string
		want       string
	}{
		{bindIP: "127.0.0.1", want: "127.0.0.1"},
		{bindIP: "0.0.0.0", want: "127.0.0.1"},
		{bindIP: "::", want: "::1"},
		{bindIP: "192.168.1.5", want: "192.168.1.5"},
		{bindIP: "0.0.0.0", remoteHost: "docker", want: "docker"},
		{bindIP: "127.0.0.1", remoteHost: "docker", want: "127.0.0.1"},
	}
	for _, test := range tests {
		got := connectHost(netip.MustParseAddr(test.bindIP), test.remoteHost)
		require.Equal(t, test.want, got, "bind %s, remote %q", test.bindIP, test.remoteHost)
	}
}

func TestRemoteDaemonHost(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"unix:///var/run/docker.sock":    "",
		"npipe:////./pipe/docker_engine": "",
		"tcp://127.0.0.1:2375":           "",
		"tcp://localhost:2375":           "",
		"tcp://[::1]:2375":               "",
		"tcp://docker:2375":              "docker",
		"tcp://10.0.0.5:2376":            "10.0.0.5",
		"tcp://[2001:db8::1]:2376":       "2001:db8::1",
		"ssh://user@build-host":          "",
		"http://docker.example.com":      "",
		"https://docker.example.com":     "",
		"://bad":                         "",
	}
	for daemonHost, want := range tests {
		require.Equal(t, want, remoteDaemonHost(daemonHost), daemonHost)
	}
}

func messagesOf(messages ...jsonstream.Message) iter.Seq2[jsonstream.Message, error] {
	return func(yield func(jsonstream.Message, error) bool) {
		for _, message := range messages {
			if !yield(message, nil) {
				return
			}
		}
	}
}

func TestCopyPullOutput(t *testing.T) {
	t.Parallel()

	var output strings.Builder
	err := copyPullOutput(messagesOf(
		jsonstream.Message{Status: "Pulling from library/postgres", ID: "18-alpine"},
		jsonstream.Message{Status: "Downloading", ID: "abc", Progress: &jsonstream.Progress{Current: 1}},
		jsonstream.Message{Aux: nil},
		jsonstream.Message{Status: "Pull complete", ID: "abc"},
	), &output)
	require.NoError(t, err)
	require.Equal(t, "18-alpine: Pulling from library/postgres\nabc: Downloading\nabc: Pull complete\n", output.String())
}

// TestCopyPullOutputReturnsStreamError covers a pull that fails inside a successful HTTP response.
// Those errors used to be discarded.
func TestCopyPullOutputReturnsStreamError(t *testing.T) {
	t.Parallel()

	err := copyPullOutput(messagesOf(
		jsonstream.Message{Status: "Downloading", ID: "abc"},
		jsonstream.Message{Error: &jsonstream.Error{Message: "unexpected EOF"}},
		jsonstream.Message{Status: "not reached"},
	), io.Discard)
	require.ErrorContains(t, err, "unexpected EOF")

	readErr := errors.New("broken stream")
	err = copyPullOutput(func(yield func(jsonstream.Message, error) bool) {
		yield(jsonstream.Message{}, readErr)
	}, io.Discard)
	require.ErrorIs(t, err, readErr)
}

func TestStartRequiresImage(t *testing.T) {
	t.Parallel()

	_, err := (&Manager{}).Start(t.Context(), "  ")
	require.ErrorContains(t, err, "image must not be empty")
}
