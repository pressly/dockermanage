package dockerops

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
)

// newFakeDocker returns a client for a fake Docker API. remove answers each container removal
// request, with the number of the request starting at 1.
func newFakeDocker(t *testing.T, remove func(call int32) (int, string)) *client.Client {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Api-Version", "1.52")
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, "/_ping"):
			writer.WriteHeader(http.StatusOK)
		case request.Method == http.MethodDelete && strings.HasSuffix(request.URL.Path, "/containers/abc"):
			status, message := remove(calls.Add(1))
			writer.WriteHeader(status)
			if message != "" {
				_, _ = writer.Write([]byte(`{"message":"` + message + `"}`))
			}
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
	return dockerClient
}

const inProgress = "removal of container abc is already in progress"

// TestRemoveContainerReportsFailedConcurrentRemoval covers a removal that Docker already started and
// that then fails. RemoveContainer used to wait for the container to disappear, which never
// happens, so it blocked until ctx ended.
func TestRemoveContainerReportsFailedConcurrentRemoval(t *testing.T) {
	t.Parallel()

	dockerClient := newFakeDocker(t, func(call int32) (int, string) {
		if call == 1 {
			return http.StatusConflict, inProgress
		}
		return http.StatusInternalServerError, "unable to remove filesystem"
	})
	err := RemoveContainer(t.Context(), dockerClient, "abc")
	require.ErrorContains(t, err, "unable to remove filesystem")
}

func TestRemoveContainerWaitsForConcurrentRemoval(t *testing.T) {
	t.Parallel()

	dockerClient := newFakeDocker(t, func(call int32) (int, string) {
		if call < 3 {
			return http.StatusConflict, inProgress
		}
		return http.StatusNotFound, "No such container: abc"
	})
	require.NoError(t, RemoveContainer(t.Context(), dockerClient, "abc"))
}

func TestRemoveContainerReturnsOtherConflicts(t *testing.T) {
	t.Parallel()

	dockerClient := newFakeDocker(t, func(int32) (int, string) {
		return http.StatusConflict, "container is paused"
	})
	require.ErrorContains(t, RemoveContainer(t.Context(), dockerClient, "abc"), "container is paused")
}
