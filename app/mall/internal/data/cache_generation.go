package data

import (
	"context"
	"crypto/rand"
	"fmt"
	"hash/fnv"
	"strconv"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/redis/go-redis/v9"
)

const (
	cacheGenerationBuckets = 4096
	cacheEpochKey          = "cache:epoch:v1"
)

type cacheVersion struct {
	epoch      string
	generation int64
}

// Sample both keys atomically so a reconnect cannot pair the old counter
// with the new epoch. The epoch lives alongside the non-expiring counters;
// after a nonpersistent restart, only TTL'd values written by old readers
// can reappear, and their old epoch makes those values unreachable.
var loadCacheVersion = redis.NewScript(`
local generation = redis.call('GET', KEYS[2]) or '0'
local epoch = redis.call('GET', KEYS[1])
if not epoch then
    epoch = ARGV[1]
    redis.call('SET', KEYS[1], epoch)
end
return {epoch, generation}
`)

// Outbox targets use logical keys. Map them here and on reads, so both the
// fast path and replay share a fixed pool of non-expiring counters. Collisions
// only invalidate more often: cached values still include the full entity ID.
func cacheGenerationStorageKey(key string) string {
	switch key {
	case "product:list:gen", "category:list:gen", "event:list:gen", "order:all:gen":
		return key
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key))
	return "cache:gen:v2:" + strconv.FormatUint(uint64(hash.Sum32()%cacheGenerationBuckets), 10)
}

// cacheGeneration starts at zero for a missing counter. Writers advance the
// counter after commit. A zero-value cacheVersion disables caching on errors
// rather than falling back to a potentially stale namespace or counter.
func cacheGeneration(ctx context.Context, rdb *redis.Client, logger *log.Helper, key string) cacheVersion {
	if rdb == nil {
		return cacheVersion{}
	}
	values, err := loadCacheVersion.Run(ctx, rdb, []string{cacheEpochKey, cacheGenerationStorageKey(key)}, rand.Text()).StringSlice()
	if err == nil {
		if len(values) == 2 && values[0] != "" {
			if generation, parseErr := strconv.ParseInt(values[1], 10, 64); parseErr == nil && generation >= 0 {
				return cacheVersion{epoch: values[0], generation: generation}
			}
		}
		err = fmt.Errorf("invalid cache epoch or generation")
	}
	cacheFailure(ctx, logger, "get_generation", key, err)
	return cacheVersion{}
}

func bumpCacheGeneration(ctx context.Context, rdb *redis.Client, logger *log.Helper, key string) {
	scheduleCacheInvalidation(ctx, rdb, logger, []string{key}, nil)
}

// readCacheGeneration avoids even Redis metadata reads inside a transaction.
func readCacheGeneration(ctx context.Context, rdb *redis.Client, logger *log.Helper, key string) cacheVersion {
	if inTransaction(ctx) {
		return cacheVersion{}
	}
	return cacheGeneration(ctx, rdb, logger, key)
}
