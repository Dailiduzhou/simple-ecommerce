package job

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"
)

type drainRecorder struct {
	// sizes are the row counts of the scripted batches; later calls see none.
	sizes []int
	calls int
	// hold makes every call after the scripted batches wait for the run's
	// deadline, like a batch slower than the time left in the budget.
	hold bool
	err  error
}

func (r *drainRecorder) FlushCacheInvalidations(ctx context.Context, _ int32) (int, error) {
	r.calls++
	if r.hold && r.calls > len(r.sizes) {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	if r.err != nil {
		return 0, r.err
	}
	if r.calls <= len(r.sizes) {
		return r.sizes[r.calls-1], nil
	}
	return 0, nil
}

func TestCacheInvalidationWorkerDrainsUntilAShortBatch(t *testing.T) {
	repo := &drainRecorder{sizes: []int{1000, 1000, 350}}
	require.NoError(t, NewCacheInvalidationWorker(repo).Work(context.Background(), &river.Job[biz.CacheInvalidationArgs]{}))
	require.Equal(t, 3, repo.calls, "two full batches must be followed by the short one that ends the run")
}

func TestCacheInvalidationWorkerRunsOneBatchWhenTheOutboxIsDrained(t *testing.T) {
	repo := &drainRecorder{sizes: []int{12}}
	require.NoError(t, NewCacheInvalidationWorker(repo).Work(context.Background(), &river.Job[biz.CacheInvalidationArgs]{}))
	require.Equal(t, 1, repo.calls)
}

// The budget only bounds one run. Rows left behind are picked up by the next
// scheduled run, so spending it is not a job failure.
func TestCacheInvalidationWorkerBudgetIsNotAFailure(t *testing.T) {
	repo := &drainRecorder{sizes: []int{1000}, hold: true}
	worker := NewCacheInvalidationWorker(repo)
	worker.budget = 20 * time.Millisecond
	require.NoError(t, worker.Work(context.Background(), &river.Job[biz.CacheInvalidationArgs]{}))
	require.Equal(t, 2, repo.calls)
}

func TestCacheInvalidationWorkerReportsFailuresAndShutdown(t *testing.T) {
	want := errors.New("redis unavailable")
	repo := &drainRecorder{err: want}
	err := NewCacheInvalidationWorker(repo).Work(context.Background(), &river.Job[biz.CacheInvalidationArgs]{})
	require.ErrorIs(t, err, want)
	require.Equal(t, 1, repo.calls)

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	repo = &drainRecorder{sizes: []int{1000}, hold: true}
	go func() { stopped <- NewCacheInvalidationWorker(repo).Work(ctx, &river.Job[biz.CacheInvalidationArgs]{}) }()
	cancel()
	require.ErrorIs(t, <-stopped, context.Canceled, "a shutdown is not mistaken for a spent budget")
}
