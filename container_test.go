package dockermanage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func newTestContainer() *Container {
	return &Container{
		manager: &Manager{logger: slog.New(slog.DiscardHandler)},
		id:      "test",
	}
}

func TestWaitReadyRetriesUntilReady(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		calls := 0
		err := newTestContainer().WaitReady(t.Context(), func(context.Context, *Container) error {
			calls++
			if calls < 3 {
				return errors.New("not ready")
			}
			return nil
		}, WithPollInterval(time.Second))
		require.NoError(t, err)
		require.Equal(t, 3, calls)
	})
}

func TestWaitReadyUsesContextDeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		notReady := errors.New("not ready")
		started := time.Now()
		err := newTestContainer().WaitReady(ctx, func(context.Context, *Container) error {
			return notReady
		}, WithPollInterval(time.Second))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, err, notReady)
		require.Equal(t, 5*time.Second, time.Since(started))
	})
}

func TestWaitReadyDefaultTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		err := newTestContainer().WaitReady(t.Context(), func(context.Context, *Container) error {
			return errors.New("not ready")
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, defaultReadinessTimeout, time.Since(started))
	})
}

func TestWaitReadyStopsWhenContainerExits(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		container := newTestContainer()
		exited := errors.New("container exited with code 1")
		container.waitExit = func(ctx context.Context) error {
			select {
			case <-time.After(2 * time.Second):
				return exited
			case <-ctx.Done():
				return nil
			}
		}
		started := time.Now()
		// The check blocks until its context ends, like an HTTP probe without its own timeout. The
		// exit must cancel it.
		err := container.WaitReady(t.Context(), func(ctx context.Context, _ *Container) error {
			<-ctx.Done()
			return ctx.Err()
		})
		require.ErrorIs(t, err, exited)
		require.Equal(t, 2*time.Second, time.Since(started))
	})
}

func TestWaitReadyKeepsLastUsefulError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		notReady := errors.New("no response")
		calls := 0
		err := newTestContainer().WaitReady(ctx, func(ctx context.Context, _ *Container) error {
			calls++
			if calls == 1 {
				return notReady
			}
			// Later checks end only because the context ends.
			<-ctx.Done()
			return ctx.Err()
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, err, notReady)
	})
}

// TestWaitReadyKeepsCheckTimeout covers a check with its own timeout for each attempt. Its
// deadline errors used to be dropped, so the final error had no "last error" part.
func TestWaitReadyKeepsCheckTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		err := newTestContainer().WaitReady(ctx, func(ctx context.Context, _ *Container) error {
			attemptCtx, cancelAttempt := context.WithTimeout(ctx, time.Second)
			defer cancelAttempt()
			<-attemptCtx.Done()
			return fmt.Errorf("dial: %w", attemptCtx.Err())
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "last error: dial: context deadline exceeded")
	})
}

func TestWaitReadyTimeoutIncludesLogTail(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		container := newTestContainer()
		container.readLogTail = func(context.Context) string { return "listening on port 1234" }
		err := container.WaitReady(ctx, func(context.Context, *Container) error {
			return errors.New("not ready")
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "listening on port 1234")
	})
}

func TestWaitReadyValidatesInput(t *testing.T) {
	t.Parallel()

	container := newTestContainer()
	require.ErrorContains(t, container.WaitReady(t.Context(), nil), "readiness function must not be nil")
	err := container.WaitReady(t.Context(), func(context.Context, *Container) error {
		return nil
	}, WithPollInterval(0))
	require.ErrorContains(t, err, "interval must be positive")
}

func TestExecRequiresCmd(t *testing.T) {
	t.Parallel()

	_, err := newTestContainer().Exec(t.Context(), nil)
	require.ErrorContains(t, err, "cmd must not be empty")
}

func TestWaitReadyWithDoneContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls := 0
	err := newTestContainer().WaitReady(ctx, func(context.Context, *Container) error {
		calls++
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 0, calls)
}
