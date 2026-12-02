//go:build integration

package data

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	userv1 "github.com/Dailiduzhou/simple-ecommerce/api/user/v1"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/server/middleware"
	"github.com/Dailiduzhou/simple-ecommerce/pkg/pwdhash"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type loginCountingRepo struct {
	biz.UserRepo
	reads atomic.Int64
	hash  string
}

func (r *loginCountingRepo) GetUserByPhoneHash(context.Context, string) (*biz.User, error) {
	r.reads.Add(1)
	return &biz.User{ID: 1, PasswordHash: r.hash}, nil
}

func TestProjectionCacheRejectsSessionRedisAliasIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	sessionAddr := f.rdb.Options().Addr
	ip, port, err := net.SplitHostPort(sessionAddr)
	require.NoError(t, err)
	if ip != "127.0.0.1" {
		t.Skip("the session Redis fixture needs an IPv4 loopback address for the alias test")
	}
	sessions := redis.NewClient(f.rdb.Options())
	alias := net.JoinHostPort("::ffff:127.0.0.1", port)
	configured, cleanup, err := NewData(&conf.Data{CacheRedis: &conf.Data_Redis{Addr: alias, Db: 14}}, f.pool, sessions)
	require.NoError(t, err)
	t.Cleanup(cleanup)

	key := f.prefix + ":cache_only"
	for range 2 {
		err := configured.rdb.Set(f.ctx, key, "cache", time.Minute).Err()
		require.ErrorContains(t, err, "cache Redis must use a separate instance")
	}
	verifyClient := redis.NewClient(&redis.Options{Addr: sessionAddr, DB: 14})
	t.Cleanup(func() { _ = verifyClient.Close() })
	require.NoError(t, sessions.Ping(f.ctx).Err())
	require.Zero(t, verifyClient.Exists(f.ctx, key).Val())
	products := NewProductRepo(configured, f.tx, log.DefaultLogger)
	product, err := products.GetProduct(f.ctx, f.productID)
	require.NoError(t, err)
	require.Equal(t, f.productID, product.ID)
}

func TestProjectionCacheAtCapacityDoesNotBreakLoginIntegration(t *testing.T) {
	addr := os.Getenv("ECOMMERCE_INTEGRATION_CACHE_REDIS_ADDR")
	if addr == "" {
		t.Skip("set ECOMMERCE_INTEGRATION_CACHE_REDIS_ADDR to a dedicated cache Redis with maxmemory configured")
	}
	f := newCorrectnessFixture(t)
	sessions := redis.NewClient(f.rdb.Options())
	configured, cleanup, err := NewData(&conf.Data{CacheRedis: &conf.Data_Redis{Addr: addr}}, f.pool, sessions)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	limit, err := configured.rdb.ConfigGet(f.ctx, "maxmemory").Result()
	require.NoError(t, err)
	maxBytes, err := strconv.Atoi(limit["maxmemory"])
	require.NoError(t, err)
	require.Greater(t, maxBytes, 0)
	require.LessOrEqual(t, maxBytes, 16<<20, "use a bounded test cache")
	genKey := redisKey("payment", f.userID, "gen")
	logger := log.NewHelper(log.DefaultLogger)
	bumpCacheGeneration(f.ctx, configured.rdb, logger, genKey)
	version := cacheGeneration(f.ctx, configured.rdb, logger, genKey)
	require.NotEmpty(t, version.epoch)
	require.Positive(t, version.generation)
	// A cache write larger than its entire memory budget must fail, and can't
	// evict the epoch or counter. Authentication uses the other instance.
	err = configured.rdb.Set(f.ctx, f.prefix+":oversized", strings.Repeat("x", maxBytes+1), time.Minute).Err()
	require.ErrorContains(t, err, "OOM")
	require.Equal(t, version, cacheGeneration(f.ctx, configured.rdb, logger, genKey))
	require.Zero(t, sessions.Exists(f.ctx, cacheGenerationStorageKey(genKey)).Val())
	hash, err := pwdhash.HashPassword("secret-pass")
	require.NoError(t, err)
	users := biz.NewUserUsecase(&loginCountingRepo{hash: hash}, NewAuthRepo(sessions, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	_, err = users.Login(f.ctx, "13800138000", "secret-pass")
	require.NoError(t, err)
}

func TestReviewLoginQuotaAcrossIPsAndInstancesIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	hash, err := pwdhash.HashPassword("secret-pass")
	require.NoError(t, err)
	repo := &loginCountingRepo{hash: hash}
	clients := make([]biz.UserUsecase, 4)
	for i := range clients {
		rdb := redis.NewClient(f.rdb.Options())
		t.Cleanup(func() { _ = rdb.Close() })
		clients[i] = biz.NewUserUsecase(repo, NewAuthRepo(rdb, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	}
	start := make(chan struct{})
	results := make(chan error, 40)
	for i := range 40 {
		go func() {
			<-start
			ctx := middleware.WithClientIP(f.ctx, fmt.Sprintf("192.0.2.%d", i+1))
			_, err := clients[i%len(clients)].Login(ctx, "13800138000", "wrong-pass")
			results <- err
		}()
	}
	close(start)
	checked, denied := 0, 0
	for range 40 {
		err := <-results
		switch {
		case userv1.IsInvalidCredentials(err):
			checked++
		case userv1.IsUserLoginLocked(err):
			denied++
		default:
			t.Fatalf("unexpected login result: %v", err)
		}
	}
	require.Equal(t, 5, checked)
	require.Equal(t, 35, denied)
	require.EqualValues(t, 5, repo.reads.Load(), "only admitted attempts reach password lookup")
	// Successful attempts also consume the shared budget; changing IP or
	// alternating a known password cannot erase concurrent reservations.
	for range 5 {
		_, err := clients[0].Login(f.ctx, "13900139000", "secret-pass")
		require.NoError(t, err)
	}
	_, err = clients[1].Login(f.ctx, "13900139000", "secret-pass")
	require.True(t, userv1.IsUserLoginLocked(err))
	// Real Redis expiration restores quota without an application clock.
	store := NewAuthRepo(f.rdb, log.DefaultLogger)
	wait, err := store.ReserveLoginAttempt(f.ctx, "recovery", 1, time.Second)
	require.NoError(t, err)
	require.Zero(t, wait)
	wait, err = store.ReserveLoginAttempt(f.ctx, "recovery", 1, time.Second)
	require.NoError(t, err)
	require.Positive(t, wait)
	require.Eventually(t, func() bool {
		wait, err := store.ReserveLoginAttempt(f.ctx, "recovery", 1, time.Second)
		return err == nil && wait == 0
	}, 3*time.Second, 25*time.Millisecond)
}
