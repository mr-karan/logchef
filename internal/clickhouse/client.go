package clickhouse

// Client connection lifecycle: options, construction, hooks, close.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/pkg/models"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Default values for query execution
const (
	// queryTimeoutGrace is added to the ClickHouse max_execution_time when
	// deriving the Go context deadline, so ClickHouse's own timeout trips first
	// (returning a proper CH error); the Go deadline is only a backstop for
	// network/driver stalls that the server-side setting can't bound.
	queryTimeoutGrace = 5 * time.Second

	// fieldValuesConcurrency bounds how many per-field distinct-value queries run
	// in parallel in GetAllFilterableFieldValues, so a wide table doesn't fan out
	// into dozens of simultaneous ClickHouse queries.
	fieldValuesConcurrency = 6

	// DefaultQueryTimeout is the default max_execution_time in seconds if not specified
	DefaultQueryTimeout = 60
	// MaxQueryTimeout is the maximum allowed timeout to prevent resource abuse
	MaxQueryTimeout = 300 // 5 minutes
)

// Client represents a connection to a ClickHouse database using the native protocol.
// It provides methods for executing queries and retrieving metadata.
type Client struct {
	leaseMu sync.Mutex
	leases  int
	retired bool

	conn       driver.Conn // Driver pool; it redials dead connections itself.
	logger     *slog.Logger
	queryHooks []QueryHook    // Hooks to execute before/after queries; fixed at construction.
	sourceID   string         // Source ID for metrics tracking
	source     *models.Source // Source model for metrics with meaningful labels
	metrics    *metrics.ClickHouseMetrics
	// querySettings holds per-source ClickHouse settings applied to every query
	// context (e.g. max_result_rows, readonly). Nil when the source configures none.
	querySettings clickhouse.Settings
	// dials counts the connections the driver dialed; each may reach another server.
	dials atomic.Uint64
	// throwModes are the overflow modes the server knows, sent as throw.
	throwModes    serverFact[clickhouse.Settings]
	flattenedJSON serverFact[bool]
	// memoryCap is the user's max_memory_usage and its constraint, the
	// lower when both are set, or 0 for none.
	memoryCap serverFact[int64]
}

// ClientOptions holds configuration for establishing a new ClickHouse client connection.
type ClientOptions struct {
	deferMetrics bool

	Host      string         // Hostname or IP address.
	Database  string         // Target database name.
	Username  string         // Username for authentication.
	Password  string         // Password for authentication.
	Settings  map[string]any // Additional ClickHouse settings (e.g., max_execution_time).
	SourceID  string         // Source ID for metrics tracking.
	Source    *models.Source // Source model for enhanced metrics.
	TLSEnable bool           // Enable TLS for the connection.
	// QuerySettings are per-source ClickHouse settings applied to every query
	// context (not as connection defaults), so they can override LogChef's
	// per-query defaults for caps/timeouts/read-only. Only set settings appear.
	QuerySettings map[string]any
	// QueryHooks run after the default failure-logging hook on every query.
	QueryHooks []QueryHook
}

// NewClient establishes a new connection to a ClickHouse server using the native protocol.
// It takes connection options and a logger, creates the connection, and returns a Client instance.
// Note: This does not automatically verify the connection with a ping - callers should do that if needed.
func NewClient(opts ClientOptions, logger *slog.Logger) (*Client, error) {
	// Ensure host includes the native protocol port if not specified.
	// Default to 9440 for TLS connections, 9000 for plaintext.
	host := opts.Host
	if !strings.Contains(host, ":") {
		if opts.TLSEnable {
			host += ":9440"
		} else {
			host += ":9000"
		}
	}

	// Build TLS config if enabled. Uses the system root CA pool; operators
	// who need a custom CA bundle should install it into the OS trust store.
	var tlsCfg *tls.Config
	if opts.TLSEnable {
		rootCAs, err := x509.SystemCertPool()
		if err != nil {
			logger.Warn("failed to load system cert pool, falling back to empty pool", "error", err)
			rootCAs = x509.NewCertPool()
		}
		tlsCfg = &tls.Config{
			RootCAs:    rootCAs,
			MinVersion: tls.VersionTLS12,
		}
	}

	const dialTimeout = 10 * time.Second
	client := &Client{
		logger:     logger,
		queryHooks: append([]QueryHook{NewLogQueryHook(logger, false)}, opts.QueryHooks...),
		sourceID:   opts.SourceID,
		source:     opts.Source,
	}
	client.throwModes = serverFact[clickhouse.Settings]{dials: &client.dials, read: client.readThrowModes}
	client.flattenedJSON = serverFact[bool]{dials: &client.dials, read: client.readFlattenedJSON}
	client.memoryCap = serverFact[int64]{dials: &client.dials, read: client.readMemoryCap}
	dial := newDialContext(tlsCfg, dialTimeout)
	options := &clickhouse.Options{
		Addr: []string{host},
		Auth: clickhouse.Auth{
			Database: opts.Database,
			Username: opts.Username,
			Password: opts.Password,
		},
		Settings: clickhouse.Settings{
			// Default settings.
			"max_execution_time": 60,
		},
		DialTimeout: dialTimeout,
		DialContext: func(ctx context.Context, addr string) (net.Conn, error) {
			conn, err := dial(ctx, addr)
			if err == nil {
				client.dials.Add(1)
			}
			return conn, err
		},
		Compression: &clickhouse.Compression{
			Method: clickhouse.CompressionLZ4,
		},
		Protocol: clickhouse.Native,
		TLS:      tlsCfg,
	}

	// Apply any additional user-provided settings.
	if opts.Settings != nil {
		maps.Copy(options.Settings, opts.Settings)
	}

	logger.Debug("creating clickhouse connection",
		"host", host,
		"database", opts.Database,
		"protocol", "native",
		"tls", opts.TLSEnable,
	)

	if opts.Source != nil {
		options.DialStrategy = (&managedDial{}).connect
	}

	conn, err := clickhouse.Open(options)
	if err != nil {
		return nil, fmt.Errorf("creating clickhouse connection: %w", err)
	}
	client.conn = conn
	if len(opts.QuerySettings) > 0 {
		client.querySettings = maps.Clone(clickhouse.Settings(opts.QuerySettings))
	}

	// Execution metrics are recorded once by executeQueryWithHooks.
	if opts.Source != nil && !opts.deferMetrics {
		client.metrics = metrics.NewClickHouseMetrics(opts.Source)
	}

	return client, nil
}

// executeQueryWithHooks wraps the execution of a query function (`fn`)
// with the registered BeforeQuery and AfterQuery hooks.
func (c *Client) executeQueryWithHooks(ctx context.Context, query string, fn func(context.Context) error) (err error) {
	start := time.Now()
	result := &queryMetricsResult{rowsReturned: -1}
	ctx = context.WithValue(ctx, queryMetricsResultKey{}, result)
	defer func() {
		if c.metrics != nil {
			c.metrics.RecordQueryMetrics(metrics.DetermineQueryType(query), err == nil,
				time.Since(start), result.rowsReturned, metrics.DetermineErrorType(err), IsTimeoutError(err))
		}
	}()

	// Execute BeforeQuery hooks.
	for _, hook := range c.queryHooks {
		hookCtx, hookErr := hook.BeforeQuery(ctx, query)
		err = hookErr
		if err != nil {
			// If a hook fails, log and return the error immediately.
			c.logger.Error("query hook BeforeQuery failed", "hook", fmt.Sprintf("%T", hook), "error", err)
			return fmt.Errorf("BeforeQuery hook failed: %w", err)
		}
		ctx = hookCtx //nolint:fatcontext // each hook derives from the previous hook's context by design
	}

	// Execute the actual query function.
	err = fn(ctx) // This might be conn.Query, conn.Exec, etc.
	duration := time.Since(start)

	// Execute AfterQuery hooks, regardless of query success/failure.
	for _, hook := range c.queryHooks {
		// Hooks should ideally handle logging internally if needed.
		hook.AfterQuery(ctx, query, err, duration)
	}

	return publicQueryError(err)
}

// Close releases the underlying connection pool.
func (c *Client) Close() error {
	if c.metrics != nil {
		c.metrics.Unregister()
	}
	return c.conn.Close()
}

// queryResultRows runs a result query and returns its rows and the settings
// it sent. LogChef owns the settings and the progress and profile callbacks
// for result queries. Other driver options and callbacks are inherited from
// the hook context.
func (c *Client) queryResultRows(ctx context.Context, query string, opts QueryOptions, progress *queryProgress) (rows driver.Rows, settings clickhouse.Settings, err error) {
	ctx = clickhouse.Context(ctx, clickhouse.WithProgress(progress.add), clickhouse.WithProfileInfo(progress.profile))
	settings, err = c.send(ctx, func(ctx context.Context) (clickhouse.Settings, error) {
		return c.resultQuerySettings(ctx, opts)
	}, func(ctx context.Context) (err error) {
		rows, err = c.conn.Query(ctx, query)
		return err
	})
	return rows, settings, err
}

// queryOwn runs one of Logchef's own queries, such as a table's metadata or
// stats, with ownQuerySettings.
func (c *Client) queryOwn(ctx context.Context, timeoutSeconds int, query string, args ...any) (rows driver.Rows, err error) {
	return c.queryOwnWithSettings(ctx, timeoutSeconds, nil, query, args...)
}

// queryOwnWithSettings applies query-specific caps before the shared guards.
func (c *Client) queryOwnWithSettings(ctx context.Context, timeoutSeconds int, extra clickhouse.Settings, query string, args ...any) (rows driver.Rows, err error) {
	_, err = c.send(ctx, func(ctx context.Context) (clickhouse.Settings, error) {
		return c.ownQuerySettings(ctx, timeoutSeconds, extra)
	}, func(ctx context.Context) (err error) {
		rows, err = c.conn.Query(ctx, query, args...)
		return err
	})
	return rows, err
}
