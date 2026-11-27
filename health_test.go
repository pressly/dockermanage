package dockermanage

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
)

// newHealthContainer returns a container whose Docker client talks to a fake Docker API. health
// returns the "Health" field of the container state for each inspect request, with the number of
// the request starting at 1. A nil result means that the container has no health check.
func newHealthContainer(t *testing.T, health func(call int32) map[string]any) *Container {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Api-Version", "1.52")
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, "/_ping"):
			writer.WriteHeader(http.StatusOK)
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/containers/abc/json"):
			state := map[string]any{"Running": true}
			if containerHealth := health(calls.Add(1)); containerHealth != nil {
				state["Health"] = containerHealth
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"Id": "abc", "State": state})
		default:
			writer.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(server.Close)
	dockerClient, err := client.New(client.WithHost("tcp://" + server.Listener.Addr().String()))
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, dockerClient.Close())
	})
	return &Container{
		manager: &Manager{dockerClient: dockerClient, logger: slog.New(slog.DiscardHandler)},
		id:      "abc",
	}
}

func TestHealthyWaitsUntilHealthy(t *testing.T) {
	t.Parallel()

	statuses := []string{"starting", "unhealthy", "healthy"}
	var lastCall atomic.Int32
	c := newHealthContainer(t, func(call int32) map[string]any {
		lastCall.Store(call)
		return map[string]any{"Status": statuses[min(int(call), len(statuses))-1]}
	})
	err := c.WaitReady(t.Context(), Healthy, WithPollInterval(time.Millisecond))
	require.NoError(t, err)
	require.Equal(t, int32(3), lastCall.Load())
}

func TestHealthyWithoutHealthCheckReturnsAtOnce(t *testing.T) {
	t.Parallel()

	var lastCall atomic.Int32
	c := newHealthContainer(t, func(call int32) map[string]any {
		lastCall.Store(call)
		return nil
	})
	err := c.WaitReady(t.Context(), Healthy, WithPollInterval(time.Millisecond))
	require.ErrorContains(t, err, "container abc did not become ready: container has no health check")
	require.NotErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, int32(1), lastCall.Load())
}

func TestHealthyTimeoutIncludesHealthCheckOutput(t *testing.T) {
	t.Parallel()

	c := newHealthContainer(t, func(int32) map[string]any {
		return map[string]any{
			"Status": "unhealthy",
			"Log": []map[string]any{
				{"ExitCode": 1, "Output": "old output"},
				{"ExitCode": 1, "Output": "connection refused\n"},
			},
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := c.WaitReady(ctx, Healthy, WithPollInterval(time.Millisecond))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "health status is unhealthy: connection refused")
}
