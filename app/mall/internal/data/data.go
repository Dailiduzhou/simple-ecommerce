package data

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	dbmigrations "github.com/Dailiduzhou/simple-ecommerce/app/mall/db"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	alipayv3 "github.com/go-pay/gopay/alipay/v3"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/google/wire"
)

// ProviderSet is data providers.
var ProviderSet = wire.NewSet(
	NewPaymentReconciliationRepo, NewCacheInvalidationRepo, NewCommunityUserRepo, NewCommunityPolicy, NewMediaPolicy, NewObjectStorage, NewWriteLimiter, NewBrowsingHistoryRepo, NewPostRepo, NewCommentRepo, NewMediaRepo,
	NewPgxPool, NewMediaIOPool, NewConfiguredRiverClient, NewRiverInsertClient, NewPaymentRiverErrorHandler, NewData, NewRedisClient, NewAuthRepo, NewUserRepo, NewShippingAddressRepo, NewProductRepo, NewCategoryRepo, NewEventRepo, NewOrderRepoWithJobs, NewOrderPolicy, NewPaymentPolicy, NewPaymentAdapters, NewPaymentRepoWithJobs, NewPaymentMQRepoForWire, NewPaymentNotificationRepo, NewOrderExpiryRepo, NewTransaction, NewSnowflakeIDGenerator,
	wire.Bind(new(biz.PaymentReconciliationRepo), new(*PaymentReconciliationRepo)),
	wire.Bind(new(biz.CacheInvalidationRepo), new(*CacheInvalidationRepo)),
	wire.Bind(new(biz.AuthRepo), new(*AuthRepo)),
	wire.Bind(new(biz.UserRepo), new(*CommunityUserRepo)),
	wire.Bind(new(biz.BrowsingHistoryRepo), new(*BrowsingHistoryRepo)),
	wire.Bind(new(biz.PostRepo), new(*PostRepo)),
	wire.Bind(new(biz.CommentRepo), new(*CommentRepo)),
	wire.Bind(new(biz.MediaRepo), new(*MediaRepo)),
	wire.Bind(new(biz.ShippingAddressRepo), new(*ShippingAddressRepo)),
	wire.Bind(new(biz.ProductRepo), new(*ProductRepo)),
	wire.Bind(new(biz.CategoryRepo), new(*CategoryRepo)),
	wire.Bind(new(biz.EventRepo), new(*EventRepo)),
	wire.Bind(new(biz.OrderRepo), new(*OrderRepo)),
	wire.Bind(new(biz.OrderFulfillmentRepo), new(*OrderRepo)),
	wire.Bind(new(biz.OrderMQRepo), new(*PaymentMQRepo)),
	wire.Bind(new(biz.PaymentRepo), new(*PaymentRepo)),
	wire.Bind(new(biz.PaymentMQRepo), new(*PaymentMQRepo)),
	wire.Bind(new(biz.PaymentNotificationRepo), new(*PaymentNotificationRepo)),
	wire.Bind(new(biz.OrderExpiryRepo), new(*OrderExpiryRepo)),
	wire.Bind(new(biz.IDGenerator), new(*snowflakeGenerator)),
)

type RiverInsertClient struct {
	client *river.Client[pgx.Tx]
}

func NewRiverInsertClient(pool *pgxpool.Pool) (*RiverInsertClient, error) {
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		return nil, fmt.Errorf("create river insert client: %w", err)
	}
	return &RiverInsertClient{client: client}, nil
}

func NewOrderPolicy(c *conf.Payment) biz.OrderPolicy {
	if c == nil {
		return biz.OrderPolicy{PaymentTimeout: 30 * time.Minute}
	}
	return biz.OrderPolicy{PaymentTimeout: durationOrDefault(c.OrderPaymentTimeout, 30*time.Minute)}
}

func NewPaymentPolicy(c *conf.Payment) biz.PaymentPolicy {
	policy := biz.PaymentPolicy{
		PrepayLeaseDuration: 30 * time.Second,
		PollInitialDelay:    5 * time.Second,
		PollInterval:        10 * time.Second,
		PollMaxCount:        30,
	}
	if c == nil {
		return policy
	}
	policy.PrepayLeaseDuration = durationOrDefault(c.PrepayLeaseDuration, policy.PrepayLeaseDuration)
	if c.CheckPayJob != nil {
		policy.PollInitialDelay = durationOrDefault(c.CheckPayJob.InitialDelay, policy.PollInitialDelay)
		policy.PollInterval = durationOrDefault(c.CheckPayJob.PollInterval, policy.PollInterval)
		if c.CheckPayJob.MaxPolls > 0 {
			policy.PollMaxCount = int(c.CheckPayJob.MaxPolls)
		}
	}
	return policy
}

type (
	ctxTxKey      struct{}
	ctxRawPgTxKey struct{}
)

// Data .
type Data struct {
	pool *pgxpool.Pool
	rdb  *redis.Client // Dedicated projection cache, never used for auth or rate limits.
	q    db.Querier
	sg   *singleflight.Group
}

// NewData .
func NewData(c *conf.Data, pool *pgxpool.Pool, sessionRedis *redis.Client) (*Data, func(), error) {
	var cacheRedis *redis.Client
	if cfg := c.GetCacheRedis(); cfg.GetAddr() != "" {
		options := redisOptions(cfg)
		options.OnConnect = func(ctx context.Context, cacheConn *redis.Conn) error {
			return verifyCacheRedisInstance(ctx, cacheConn, sessionRedis)
		}
		cacheRedis = redis.NewClient(options)
	}
	cleanup := func() {
		if cacheRedis != nil {
			_ = cacheRedis.Close()
		}
		if sessionRedis != nil {
			_ = sessionRedis.Close()
		}
		log.Info("closing the data resources")
	}
	return &Data{
		pool: pool,
		rdb:  cacheRedis,
		q:    db.New(pool),
		sg:   &singleflight.Group{},
	}, cleanup, nil
}

func NewRedisClient(c *conf.Data) (*redis.Client, error) {
	if c == nil || c.Redis == nil || c.Redis.Addr == "" {
		return nil, fmt.Errorf("redis address is required")
	}
	rdb := redis.NewClient(redisOptions(c.Redis))
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		rdb.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return rdb, nil
}

func redisOptions(c *conf.Data_Redis) *redis.Options {
	network := c.Network
	if network == "" {
		network = "tcp"
	}
	return &redis.Options{
		ContextTimeoutEnabled: true,
		Network:               network,
		Addr:                  c.Addr,
		Password:              c.Password,
		DB:                    int(c.Db),
		DialTimeout:           durationOrDefault(c.DialTimeout, 5*time.Second),
		ReadTimeout:           durationOrDefault(c.ReadTimeout, time.Second),
		WriteTimeout:          durationOrDefault(c.WriteTimeout, time.Second),
	}
}

// Check the actual cache connection on first use and after reconnects. A
// failed handshake leaves projections on PostgreSQL until Redis can be verified.
func verifyCacheRedisInstance(ctx context.Context, cacheConn *redis.Conn, sessionRedis *redis.Client) error {
	if sessionRedis == nil {
		return fmt.Errorf("session Redis is required to verify cache isolation")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cacheID, err := redisRunID(cacheConn.Info(ctx, "server").Result())
	if err != nil {
		return fmt.Errorf("verify cache Redis instance: %w", err)
	}
	sessionID, err := redisRunID(sessionRedis.Info(ctx, "server").Result())
	if err != nil {
		return fmt.Errorf("verify session Redis instance: %w", err)
	}
	if cacheID == sessionID {
		return fmt.Errorf("cache Redis must use a separate instance from session Redis")
	}
	return nil
}

func redisRunID(info string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(info, "\n") {
		if value, ok := strings.CutPrefix(line, "run_id:"); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value), nil
		}
	}
	return "", fmt.Errorf("Redis INFO server is missing run_id")
}

func durationOrDefault(value *durationpb.Duration, fallback time.Duration) time.Duration {
	if value == nil || value.AsDuration() <= 0 {
		return fallback
	}
	return value.AsDuration()
}

// PostgreSQL accepts "s"/"ms"/"min" style units only, not Go durations.
const (
	// transaction.run gives every transaction 30 seconds; no statement may
	// legitimately outlive it.
	runtimeStatementTimeout = "30s"
	runtimeLockTimeout      = "10s"
	// A media session can queue behind the lock holder's 45-second I/O before
	// its own statement starts.
	mediaIOStatementTimeout = "60s"
)

// River queue widths. A running job may hold a database connection for its
// whole run, so the runtime pool is sized from them.
const (
	paymentsQueueWorkers = 10
	ordersQueueWorkers   = 10
	// Headroom for River's own services (notifier, completer, rescuer) and
	// concurrent HTTP requests.
	runtimePoolHeadroom = 16
	runtimePoolMinConns = 4
	// Media workers hold one session each while storing or deleting objects;
	// the headroom admits HTTP callers completing an upload at the same time.
	mediaIOPoolHeadroom = 4
)

// riverQueueWorkers returns the maintenance and media widths; zero keeps the default.
func riverQueueWorkers(c *conf.Community) (maintenance, media int) {
	maintenance, media = 2, 2
	if c.GetMaintenanceWorkers() > 0 {
		maintenance = int(c.MaintenanceWorkers)
	}
	if c.GetMediaWorkers() > 0 {
		media = int(c.MediaWorkers)
	}
	return maintenance, media
}

func riverWorkerTotal(c *conf.Community) int32 {
	maintenance, media := riverQueueWorkers(c)
	return int32(paymentsQueueWorkers + ordersQueueWorkers + maintenance + media)
}

// NewPgxPool creates the runtime pool. pgx's default of max(4, NumCPU) is 4
// connections on a two-core host, fewer than the River workers that each hold
// one for the duration of a job; requests then queue behind them.
func NewPgxPool(c *conf.Data, community *conf.Community) (*pgxpool.Pool, func(), error) {
	if err := RunMigrations(c); err != nil {
		return nil, nil, err
	}

	config, err := pgxpool.ParseConfig(c.GetDatabase().GetSource())
	if err != nil {
		return nil, nil, fmt.Errorf("parse pgx pool config: %w", err)
	}
	config.MaxConns = riverWorkerTotal(community) + runtimePoolHeadroom
	config.MinConns = runtimePoolMinConns
	config.ConnConfig.RuntimeParams["statement_timeout"] = runtimeStatementTimeout
	config.ConnConfig.RuntimeParams["lock_timeout"] = runtimeLockTimeout
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, nil, fmt.Errorf("create pgx pool: %w", err)
	}
	cleanup := func() { pool.Close() }
	return pool, cleanup, nil
}

// MediaIOPool serves the session advisory locks that span object storage I/O
// for up to 45 seconds. It is kept apart from the runtime pool so those
// sessions never take a connection that a request or another worker needs.
type MediaIOPool struct{ *pgxpool.Pool }

func NewMediaIOPool(c *conf.Data, community *conf.Community) (*MediaIOPool, func(), error) {
	config, err := pgxpool.ParseConfig(c.GetDatabase().GetSource())
	if err != nil {
		return nil, nil, fmt.Errorf("parse media I/O pool config: %w", err)
	}
	_, media := riverQueueWorkers(community)
	config.MaxConns = int32(media + mediaIOPoolHeadroom)
	config.ConnConfig.RuntimeParams["statement_timeout"] = mediaIOStatementTimeout
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, nil, fmt.Errorf("create media I/O pool: %w", err)
	}
	return &MediaIOPool{pool}, func() { pool.Close() }, nil
}

func NewRiverClient(pool *pgxpool.Pool, workers *river.Workers, periodicJobs []*river.PeriodicJob, errorHandler *PaymentRiverErrorHandler) (*river.Client[pgx.Tx], error) {
	return NewConfiguredRiverClient(pool, workers, periodicJobs, errorHandler, nil)
}

// River job bounds. No job may legitimately outlast JobTimeout: media I/O
// sessions are capped at 45 seconds and transactions at 30. A job still
// "running" long after that belongs to a process that died mid-run (SIGKILL
// during a deploy), so it is rescued in minutes rather than River's hour.
const (
	riverJobTimeout           = time.Minute
	riverRescueStuckJobsAfter = 5 * time.Minute
	// On shutdown, running jobs get this long to finish before their contexts
	// are cancelled; it must fit inside the container's stop grace period.
	riverSoftStopTimeout = 30 * time.Second
)

// NewConfiguredRiverClient only builds the River client. All schema changes —
// including River's own migrations — run in RunMigrations under the
// disable_migrations switch and the dedicated migration_source DSN, so a
// runtime account without DDL privileges can start the application.
func NewConfiguredRiverClient(pool *pgxpool.Pool, workers *river.Workers, periodicJobs []*river.PeriodicJob, errorHandler *PaymentRiverErrorHandler, c *conf.Community) (*river.Client[pgx.Tx], error) {
	if err := conf.ValidateCommunity(c); err != nil {
		return nil, err
	}
	maintenance, media := riverQueueWorkers(c)
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			"payments":    {MaxWorkers: paymentsQueueWorkers},
			"orders":      {MaxWorkers: ordersQueueWorkers},
			"maintenance": {MaxWorkers: maintenance},
			"media":       {MaxWorkers: media},
		},
		Workers:              workers,
		PeriodicJobs:         periodicJobs,
		ErrorHandler:         errorHandler,
		JobTimeout:           riverJobTimeout,
		RescueStuckJobsAfter: riverRescueStuckJobsAfter,
		SoftStopTimeout:      riverSoftStopTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("create river client: %w", err)
	}
	return client, nil
}

func RunMigrations(c *conf.Data) error {
	// Explicit opt-out: production lets CI or a DBA own schema changes instead
	// of every pod racing to migrate with the application DSN.
	if c.GetDatabase().GetDisableMigrations() {
		log.Info("database migrations are disabled by configuration")
		return nil
	}
	source := c.GetDatabase().GetMigrationSource()
	if source == "" {
		source = c.GetDatabase().GetSource()
	}
	if source == "" {
		return fmt.Errorf("database source is required for migrations")
	}

	sourceDriver, err := iofs.New(dbmigrations.FS, "migrations")
	if err != nil {
		return fmt.Errorf("create migration source: %w", err)
	}

	m, err := migrate.NewWithSourceInstance("iofs", sourceDriver, source)
	if err != nil {
		return fmt.Errorf("create migrator: %w", err)
	}
	defer func() {
		sourceErr, databaseErr := m.Close()
		if sourceErr != nil {
			log.Errorf("close migration source: %v", sourceErr)
		}
		if databaseErr != nil {
			log.Errorf("close migration database: %v", databaseErr)
		}
	}()

	if err := m.Up(); err != nil {
		if stderrors.Is(err, migrate.ErrNoChange) {
			log.Info("database migrations are up to date")
		} else {
			return fmt.Errorf("run database migrations: %w", err)
		}
	} else {
		log.Info("database migrations applied")
	}

	// River owns its own schema; migrate it in the same controlled phase with
	// the same dedicated DSN instead of racing every River client against the
	// runtime pool.
	if err := runRiverMigrations(source); err != nil {
		return err
	}
	return nil
}

// runRiverMigrations applies River's schema using the migration DSN, never the
// runtime pool: the runtime account can then hold only DML privileges.
func runRiverMigrations(dsn string) error {
	config, err := riverMigrationPoolConfig(dsn)
	if err != nil {
		return fmt.Errorf("parse river migration DSN: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return fmt.Errorf("create river migration pool: %w", err)
	}
	defer pool.Close()

	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return fmt.Errorf("create river migrator: %w", err)
	}
	if _, err := migrator.Migrate(context.Background(), rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("run river migrations: %w", err)
	}
	log.Info("river migrations applied")
	return nil
}

// Keep migrate's private x-* options out of PostgreSQL startup parameters,
// while retaining the dedicated account and all real connection settings.
func riverMigrationPoolConfig(dsn string) (*pgxpool.Config, error) {
	endpoint, err := url.Parse(dsn)
	if err != nil {
		return nil, err
	}
	return pgxpool.ParseConfig(migrate.FilterCustomQuery(endpoint).String())
}

func NewAlipayClient(c *conf.Payment) (*alipayv3.ClientV3, error) {
	aliConf := c.GetAlipay()
	if aliConf == nil {
		return nil, fmt.Errorf("alipay configuration is missing")
	}

	if aliConf.IsProduction {
		return nil, fmt.Errorf("alipay payment only supports sandbox mode")
	}
	client, err := alipayv3.NewClientV3(aliConf.AppId, aliConf.PrivateKey, false)
	if err != nil {
		return nil, err
	}

	// 读出三张证书的 PEM 字节流交给 v3 客户端 SetCert。v3 客户端没有
	// SetCertSnByPath 之类按路径设置的 API,统一在启动期读一次比每次签名
	// 时再读要快,也避免证书丢失/权限问题延迟到首次请求才暴露。
	appCert, err := os.ReadFile(aliConf.AppCertPath)
	if err != nil {
		return nil, fmt.Errorf("read alipay app cert %q: %w", aliConf.AppCertPath, err)
	}
	rootCert, err := os.ReadFile(aliConf.AlipayRootCertPath)
	if err != nil {
		return nil, fmt.Errorf("read alipay root cert %q: %w", aliConf.AlipayRootCertPath, err)
	}
	publicCert, err := os.ReadFile(aliConf.AlipayPublicCertPath)
	if err != nil {
		return nil, fmt.Errorf("read alipay public cert %q: %w", aliConf.AlipayPublicCertPath, err)
	}
	if err := client.SetCert(appCert, rootCert, publicCert); err != nil {
		return nil, fmt.Errorf("set alipay certs: %w", err)
	}

	return client, nil
}

func (d *Data) DB(ctx context.Context) db.Querier {
	return querierFromContext(ctx, d.q)
}

func (d *Data) GetPgTx(ctx context.Context) pgx.Tx {
	return pgTxFromContext(ctx)
}

// pgTxFromContext extracts the raw pgx.Tx from the context. It is used by
// data-layer repos that need to participate in an ongoing transaction.
func pgTxFromContext(ctx context.Context) pgx.Tx {
	if tx, ok := ctx.Value(ctxRawPgTxKey{}).(pgx.Tx); ok {
		return tx
	}
	return nil
}

func querierFromContext(ctx context.Context, fallback db.Querier) db.Querier {
	if q, ok := ctx.Value(ctxTxKey{}).(db.Querier); ok {
		return q
	}
	return fallback
}
