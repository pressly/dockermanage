package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/pressly/cli"
	"github.com/pressly/dockermanage"
	"github.com/pressly/dockermanage/internal/dockerops"
	"github.com/pressly/dockermanage/internal/dockertesting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		args    []string
		wantErr string
	}{
		{args: nil, wantErr: "subcommand required"},
		{args: []string{"remove"}, wantErr: "remove"},
		{args: []string{"rm"}, wantErr: "rm needs --all"},
		{args: []string{"rm", "abc"}, wantErr: "rm takes no arguments"},
		{args: []string{"ls", "abc"}, wantErr: "ls takes no arguments"},
		{args: []string{"rm", "--force"}, wantErr: "flag provided but not defined"},
	}
	for _, test := range tests {
		var stdout, stderr bytes.Buffer
		err := run(t.Context(), test.args, &cli.RunOptions{Stdout: &stdout, Stderr: &stderr})
		require.ErrorContains(t, err, test.wantErr, test.args)
	}

	var stdout bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"--help"}, &cli.RunOptions{Stdout: &stdout, Stderr: &bytes.Buffer{}}))
	require.Contains(t, stdout.String(), "rm")
	require.Contains(t, stdout.String(), "ls")
}

func TestFormatAge(t *testing.T) {
	t.Parallel()

	require.Equal(t, "just now", formatAge(10*time.Second))
	require.Equal(t, "5m ago", formatAge(5*time.Minute))
	require.Equal(t, "3h ago", formatAge(3*time.Hour))
	require.Equal(t, "4d ago", formatAge(100*time.Hour))
}

// TestListAndRemove uses Docker. It filters on one session, so that it does not remove containers
// that other tests start at the same time.
func TestListAndRemove(t *testing.T) {
	t.Parallel()

	dockertesting.Require(t)
	ctx := t.Context()
	manager, err := dockermanage.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, manager.RemoveAll(context.WithoutCancel(ctx)))
		assert.NoError(t, manager.Close())
	})
	container, err := manager.Start(
		ctx,
		"postgres:18-alpine",
		dockermanage.WithCmd("sleep", "infinity"),
		dockermanage.WithLabel(dockermanage.ManagedLabelKey, "idle"),
	)
	require.NoError(t, err)
	sessionLabel := container.Labels()[dockerops.SessionLabelKey]
	sessionFilter := client.Filters{}.Add("label", dockerops.SessionLabelKey+"="+sessionLabel)

	dockerClient, err := client.New(client.FromEnv)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, dockerClient.Close())
	})

	var listOutput bytes.Buffer
	require.NoError(t, listContainers(ctx, dockerClient, sessionFilter, &listOutput))
	require.Contains(t, listOutput.String(), shortID(container.ID()))
	require.Contains(t, listOutput.String(), "idle")

	var removeOutput bytes.Buffer
	require.NoError(t, removeContainers(ctx, dockerClient, sessionFilter, &removeOutput))
	require.Contains(t, removeOutput.String(), "removed 1 container\n")

	containerIDs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Empty(t, containerIDs)

	listOutput.Reset()
	require.NoError(t, listContainers(ctx, dockerClient, sessionFilter, &listOutput))
	require.Equal(t, "no containers\n", listOutput.String())
}

// TestRemoveStopsWhenInterrupted covers an interrupt during rm --all. It used to print one error for
// each remaining container.
func TestRemoveStopsWhenInterrupted(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	interrupted := errors.New("interrupt signal received")
	var removeCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Api-Version", "1.52")
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, "/_ping"):
			writer.WriteHeader(http.StatusOK)
		case strings.HasSuffix(request.URL.Path, "/containers/json"):
			_, _ = writer.Write([]byte(`[{"Id":"aaaaaaaaaaaaaaaa"},{"Id":"bbbbbbbbbbbbbbbb"},{"Id":"cccccccccccccccc"}]`))
		case request.Method == http.MethodDelete:
			// The interrupt arrives while the second container is removed. Do not answer until the
			// client gives up, so that the removal does not finish first.
			if removeCalls.Add(1) == 2 {
				cancel(interrupted)
				<-request.Context().Done()
				return
			}
			writer.WriteHeader(http.StatusNoContent)
		default:
			writer.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(server.Close)
	dockerClient, err := client.New(client.WithHost("tcp://" + server.Listener.Addr().String()))
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, dockerClient.Close())
	})

	var stdout bytes.Buffer
	err = removeContainers(ctx, dockerClient, managedFilter, &stdout)
	require.ErrorIs(t, err, interrupted)
	require.ErrorContains(t, err, "stopped after removing 1 of 3 containers")
	require.Equal(t, 1, strings.Count(err.Error(), "interrupt signal received"))
	require.Equal(t, int32(2), removeCalls.Load())
	require.Equal(t, "aaaaaaaaaaaa\nremoved 1 container\n", stdout.String())
}
