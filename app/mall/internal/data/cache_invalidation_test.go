package data

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type invalidationHook struct {
	pipelines int
	commands  int
	deadline  time.Time
}

func (h *invalidationHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}
func (h *invalidationHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (h *invalidationHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.pipelines++
		h.commands += len(cmds)
		h.deadline, _ = ctx.Deadline()
		return next(ctx, cmds)
	}
}

func TestCacheInvalidationDeduplicatesAcrossCommitAndLargeOrders(t *testing.T) {
	for _, transactional := range []bool{false, true} {
		t.Run(map[bool]string{false: "post-commit", true: "transaction"}[transactional], func(t *testing.T) {
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), ContextTimeoutEnabled: true})
			t.Cleanup(func() { _ = rdb.Close() })
			require.NoError(t, rdb.Ping(context.Background()).Err())
			hook := &invalidationHook{}
			rdb.AddHook(hook)
			state := &txState{}
			apply := func(ctx context.Context) {
				for range 100 {
					scheduleCacheInvalidation(ctx, rdb, log.NewHelper(log.DefaultLogger), []string{"product:42:gen", "product:list:gen", "product:category:7:gen"}, []string{"product:42"})
				}
			}
			if transactional {
				apply(context.WithValue(context.Background(), txStateKey{}, state))
				require.Zero(t, hook.pipelines)
				require.Len(t, state.afterCommit, 1)
				state.afterCommit[0]()
			} else {
				batchCacheInvalidations(context.Background(), apply)
			}
			require.Equal(t, 1, hook.pipelines)
			require.Equal(t, 4, hook.commands)
			require.WithinDuration(t, time.Now().Add(2*time.Second), hook.deadline, time.Second)
			value, err := mr.Get("product:list:gen")
			require.NoError(t, err)
			require.Equal(t, "1", value)
		})
	}
}

func TestGenerationMetadataIsBoundedAcrossBusinessIDs(t *testing.T) {
	mr := miniredis.RunT(t)
	d := newTestData(t, nil, mr)
	ctx := context.Background()
	logger := log.NewHelper(log.DefaultLogger)
	key := redisKey("payment", 1, "gen")
	version := cacheGeneration(ctx, d.rdb, logger, key)
	require.NotEmpty(t, version.epoch)
	require.Zero(t, version.generation)
	oldKey := generationCacheKey(version, redisKey("payment", 1, "g", 0))
	require.NoError(t, d.rdb.Set(ctx, oldKey, `{"Status":"pending"}`, time.Hour).Err())
	batch := newCacheInvalidation(ctx, d.rdb, logger)
	for i := 1; i <= 32_000; i++ {
		batch.add([]string{redisKey("payment", i, "gen"), redisKey("payment", "order", i, "gen"), redisKey("payment", "out_trade_no", i, "gen")}, nil)
	}
	require.NoError(t, batch.flush())
	require.LessOrEqual(t, len(mr.Keys()), cacheGenerationBuckets+2) // Epoch plus the TTL'd value.
	current := cacheVersion{epoch: version.epoch, generation: 1}
	require.Equal(t, current, cacheGeneration(ctx, d.rdb, logger, key))
	require.True(t, mr.Exists(oldKey), "old values may remain until TTL but must not be targeted by reads")
	mr.FastForward(2 * time.Hour)
	require.False(t, mr.Exists(oldKey))
	require.Equal(t, current, cacheGeneration(ctx, d.rdb, logger, key), "metadata must outlive cached values")
}

func TestPaymentInvalidationPreservesUnrelatedPaymentCaches(t *testing.T) {
	mr := miniredis.RunT(t)
	d := newTestData(t, nil, mr)
	repo := &PaymentRepo{data: d, log: log.NewHelper(log.DefaultLogger)}
	key := versionedKeyForTest(t, d, "payment:99:g:0")
	require.NoError(t, d.rdb.Set(context.Background(), key, "unrelated", time.Minute).Err())
	repo.invalidatePayment(context.Background(), db.Payment{ID: 42, OrderID: 7, OutTradeNo: "trade-42"})
	for _, key := range []string{"payment:42:gen", "payment:order:7:gen", "payment:out_trade_no:trade-42:gen"} {
		require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(key)).Val())
	}
	require.False(t, mr.Exists(cacheGenerationStorageKey("payment:gen")))
	require.False(t, mr.Exists(cacheGenerationStorageKey("payment:99:gen")))
	require.True(t, mr.Exists(key))
}
