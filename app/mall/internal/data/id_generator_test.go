package data

import (
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestSnowflakeGenerator_ToleratesBackwardsClocksSteps(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(1)})
	require.NoError(t, err)

	wall := time.Now()
	g.now = func() time.Time { return wall }

	first := g.GenerateString()
	require.NotEmpty(t, first)

	// NTP steps the host clock back by an hour: ids must stay unique and
	// strictly increasing instead of being reissued.
	wall = wall.Add(-time.Hour)
	seen := map[string]struct{}{first: {}}
	previous, err := strconv.ParseInt(first, 10, 64)
	require.NoError(t, err)
	for i := 0; i < 16; i++ {
		id := g.GenerateString()
		_, dup := seen[id]
		require.Falsef(t, dup, "duplicate id generated after clock rollback: %s", id)
		seen[id] = struct{}{}
		current, parseErr := strconv.ParseInt(id, 10, 64)
		require.NoError(t, parseErr)
		require.Greaterf(t, current, previous, "ids must keep increasing across a rollback")
		previous = current
	}
	assert.Equal(t, int64(16), g.clockRollbacks())

	// Once the wall clock catches up, normal progress resumes.
	wall = time.Now().Add(2 * time.Hour)
	resumed, err := strconv.ParseInt(g.GenerateString(), 10, 64)
	require.NoError(t, err)
	assert.Greater(t, resumed, previous)
}

func TestSnowflakeGenerator_BorrowsMillisecondsBeyondSequenceCapacity(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(2)})
	require.NoError(t, err)

	// Freeze the clock so the 4096 ids/millisecond sequence capacity is the
	// only source of uniqueness; overflow must borrow the next millisecond.
	frozen := time.Now()
	g.now = func() time.Time { return frozen }

	const n = 5000
	seen := make(map[string]struct{}, n)
	var previous int64
	for i := 0; i < n; i++ {
		id, err := strconv.ParseInt(g.GenerateString(), 10, 64)
		require.NoError(t, err)
		require.Greaterf(t, id, previous, "iteration %d must increase", i)
		previous = id
		key := strconv.FormatInt(id, 10)
		_, dup := seen[key]
		require.Falsef(t, dup, "duplicate id at iteration %d: %s", i, key)
		seen[key] = struct{}{}
	}
	require.Equal(t, int64(0), g.clockRollbacks())
}

func TestNewSnowflakeIDGenerator_ConfPreferred(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(7)})
	require.NoError(t, err)
	require.NotNil(t, g)
	assert.Implements(t, (*biz.IDGenerator)(nil), g)
}

func TestNewSnowflakeIDGenerator_FallsBackToEnv(t *testing.T) {
	t.Setenv(EnvSnowflakeNodeID, "42")

	g, err := NewSnowflakeIDGenerator(nil)
	require.NoError(t, err)
	require.NotNil(t, g)
}

func TestNewSnowflakeIDGenerator_RejectsInvalidEnv(t *testing.T) {
	t.Setenv(EnvSnowflakeNodeID, "not-a-number")

	_, err := NewSnowflakeIDGenerator(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), EnvSnowflakeNodeID)
}

func TestNewSnowflakeIDGenerator_RequiresNodeID(t *testing.T) {
	t.Setenv(EnvSnowflakeNodeID, "")

	_, err := NewSnowflakeIDGenerator(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "snowflake node_id is required")
}

func TestNewSnowflakeIDGenerator_RejectsOutOfRange(t *testing.T) {
	t.Setenv(EnvSnowflakeNodeID, strconv.FormatInt(snowflakeMaxNode()+1, 10))

	_, err := NewSnowflakeIDGenerator(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "out of range")
}

func TestSnowflakeNodeBoundsAndExplicitZero(t *testing.T) {
	for _, node := range []int32{0, 1023, 1024, -1} {
		raw := strconv.FormatInt(int64(node), 10)
		t.Run(raw, func(t *testing.T) {
			t.Setenv(EnvSnowflakeNodeID, raw)
			fromEnv, envErr := resolveSnowflakeNodeID(&conf.Snowflake{})
			t.Setenv(EnvSnowflakeNodeID, "17") // explicit zero must win too
			fromConf, confErr := resolveSnowflakeNodeID(&conf.Snowflake{NodeId: proto.Int32(node)})
			if node < 0 || node > 1023 {
				require.ErrorContains(t, envErr, "out of range")
				require.ErrorContains(t, confErr, "out of range")
				return
			}
			require.NoError(t, envErr)
			require.NoError(t, confErr)
			require.EqualValues(t, node, fromEnv)
			require.EqualValues(t, node, fromConf)
		})
	}
}

func TestSnowflakeGenerator_GeneratesUniqueIDs(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(5)})
	require.NoError(t, err)

	const n = 200
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		id := g.GenerateString()
		assert.NotEmpty(t, id)
		_, dup := seen[id]
		assert.Falsef(t, dup, "duplicate id generated on iteration %d: %s", i, id)
		seen[id] = struct{}{}
	}
}

func TestSnowflakeGenerator_Concurrent(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(9)})
	require.NoError(t, err)

	const (
		workers       = 8
		perWorker     = 250
		expectedTotal = workers * perWorker
	)

	var wg sync.WaitGroup
	ids := make(chan string, expectedTotal)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				ids <- g.GenerateString()
			}
		}()
	}
	wg.Wait()
	close(ids)

	seen := make(map[string]struct{}, expectedTotal)
	for id := range ids {
		_, dup := seen[id]
		assert.Falsef(t, dup, "duplicate id under concurrency: %s", id)
		seen[id] = struct{}{}
	}
	assert.Equal(t, expectedTotal, len(seen))
}

func TestGenerateOrderNo32_FormatAndLength(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(3)})
	require.NoError(t, err)

	no := g.GenerateOrderNo32("AB")
	assert.Len(t, no, 32)
	assert.Equal(t, "AB", no[:2])

	wantStamp := time.Now().Format("20060102150405")
	assert.Equal(t, wantStamp, no[2:16])
	assert.Regexp(t, regexp.MustCompile(`^[0-9a-f]{16}$`), no[16:])
}

func TestGenerateOrderNo32_NormalizesPrefix(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(3)})
	require.NoError(t, err)

	tooLong := g.GenerateOrderNo32("ABCDE")
	assert.Len(t, tooLong, 32)
	assert.Equal(t, "AB", tooLong[:2])

	tooShort := g.GenerateOrderNo32("A")
	assert.Len(t, tooShort, 32)
	assert.Equal(t, "A ", tooShort[:2])
}

func TestGenerateOrderNo32_Unique(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(4)})
	require.NoError(t, err)

	const n = 200
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		no := g.GenerateOrderNo32("OD")
		assert.Len(t, no, 32)
		_, dup := seen[no]
		assert.Falsef(t, dup, "duplicate order no on iteration %d: %s", i, no)
		seen[no] = struct{}{}
	}
}

func TestGenerateOrderNo64_FormatAndLength(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(3)})
	require.NoError(t, err)

	const userID = 12345678
	no := g.GenerateOrderNo64("ABCD", userID)
	assert.Len(t, no, 64)
	assert.Equal(t, "ABCD", no[:4])

	wantStamp := time.Now().Format("20060102150405")
	assert.Equal(t, wantStamp, no[4:18])
	assert.Equal(t, base36UserID(userID), no[18:26])
	assert.Regexp(t, regexp.MustCompile(`^\d{19}$`), no[26:45])
	assert.Regexp(t, regexp.MustCompile(`^[A-Z0-9]{19}$`), no[45:])
}

func TestGenerateOrderNo64_NormalizesPrefix(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(3)})
	require.NoError(t, err)

	tooLong := g.GenerateOrderNo64("ABCDEFG", 1)
	assert.Len(t, tooLong, 64)
	assert.Equal(t, "ABCD", tooLong[:4])

	tooShort := g.GenerateOrderNo64("AB", 1)
	assert.Len(t, tooShort, 64)
	assert.Equal(t, "AB  ", tooShort[:4])
}

func TestGenerateOrderNo64_PadsUserID(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(3)})
	require.NoError(t, err)

	no := g.GenerateOrderNo64("PAY", 42)
	assert.Len(t, no, 64)
	assert.Equal(t, "00000016", no[18:26], "42 in base36, zero padded to 8")

	// A user id beyond the decimal 8-digit field must not widen the number.
	wide := g.GenerateOrderNo64("PAY", 123_456_789_012)
	assert.Len(t, wide, 64)
	assert.Equal(t, base36UserID(123_456_789_012), wide[18:26])
	assert.Len(t, base36UserID(1<<62), 8)
}

func TestGenerateOrderNo64_Unique(t *testing.T) {
	g, err := NewSnowflakeIDGenerator(&conf.Snowflake{NodeId: proto.Int32(4)})
	require.NoError(t, err)

	const (
		n      = 200
		userID = 7
	)
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		no := g.GenerateOrderNo64("PAY", userID)
		assert.Len(t, no, 64)
		_, dup := seen[no]
		assert.Falsef(t, dup, "duplicate order no on iteration %d: %s", i, no)
		seen[no] = struct{}{}
	}
}
