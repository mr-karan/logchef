package datasource

import (
	"context"
	"fmt"
	"hash/fnv"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/pkg/models"
)

const (
	// tailBatchLimit caps rows fetched per poll. A poll whose result was cut,
	// by the batch limit or a source limit, signals more rows are waiting past
	// this page; TailLogs re-polls
	// immediately instead of waiting for the next tick, so a busy boundary drains
	// rather than silently losing the remainder. The row-rate ceiling upstream
	// (server-side) is what actually drops excess rows for a sustained firehose.
	tailBatchLimit = 1000
	// tailPollTimeoutSeconds bounds each poll query tightly — a tail must never
	// block on a slow poll.
	tailPollTimeoutSeconds = 10
	// tailMaxConsecutiveFailures ends the stream after this many back-to-back
	// poll errors; transient errors below the threshold are retried next tick.
	tailMaxConsecutiveFailures = 5
	// tailMaxConsecutiveDrains bounds immediate drain pages so the ticker can
	// service cancellation and newly arriving rows between larger page bursts.
	tailMaxConsecutiveDrains = 5
	// defaultTailPollInterval is the fallback cadence when the request carries none.
	defaultTailPollInterval = 2 * time.Second
	// defaultTailLookbackMargin is the fallback re-scan window when the request
	// carries none (e.g. a caller that doesn't populate it, such as a test).
	defaultTailLookbackMargin = 5 * time.Second
	// tailMaxDedupEntries bounds the memory of the overlap deduplicator. When
	// the lookback window holds more rows, the tail shortens the window, so it
	// can miss late rows but does not repeat any.
	tailMaxDedupEntries = 25_000
)

// TailLogs polls the source table on a ticker, emitting rows newer than a
// cursor seeded from ClickHouse's own clock (see now64) rather than the app
// server's, so app/ClickHouse clock skew cannot create a gap or a backlog at
// session start. Each poll re-scans a trailing lookbackMargin window behind
// the cursor — not just the cursor itself — so rows that finish ingesting
// slightly behind the cursor (ingestion lag, batched inserts arriving after
// their own timestamp was already polled past) are still picked up. A bounded
// dedup set suppresses the overlap, and the window never reaches behind the
// rows that the set still knows.
// The margin window never
// reaches before the session's start time, so it cannot re-scan history from
// before the tail began. The cursor follows matching rows, so a filter that
// matches nothing leaves it behind and the window grows; see tailScanStart for
// how idle polls avoid reading all of it. A poll returning a full batch triggers
// a forward drain from the same lower bound using OFFSET, instead of re-fetching
// the same first page. The drain yields to the ticker after a bounded burst
// while retaining its page offset and frozen upper bound. req.Query is a
// ClickHouse SQL WHERE-fragment (conditions only), which is composed into the
// poll query.
func (p *ClickHouseProvider) TailLogs(ctx context.Context, source *models.Source, req TailRequest, emit TailEmitter) error {
	if source == nil {
		return fmt.Errorf("source is required")
	}
	if source.MetaTSField == "" {
		return fmt.Errorf("source %d does not have a timestamp field configured", source.ID)
	}

	client, release, err := p.manager.AcquireConnection(source.ID)
	if err != nil {
		return fmt.Errorf("error getting database connection for source %d: %w", source.ID, err)
	}
	defer release()

	// The poll SQL composes the filter, and SETTINGS in it could end a poll
	// early without an error. The tail would skip the rest of that page.
	if clickhouse.SettingsMayCut(buildTailPollSQL(source.GetFullTableName(), source.MetaTSField, strings.TrimSpace(req.Query), time.Time{}, time.Time{})) {
		return &ValidationError{Field: "query", Message: "the tail filter's SETTINGS can end a poll early without an error. Set every overflow mode to 'throw' and leave out max_result_rows, max_result_bytes, limit, offset and skip_unavailable_shards"}
	}

	interval := req.PollInterval
	if interval <= 0 {
		interval = defaultTailPollInterval
	}
	margin := req.LookbackMargin
	if margin <= 0 {
		margin = defaultTailLookbackMargin
	}
	filter := strings.TrimSpace(req.Query)
	now := func(ctx context.Context) time.Time {
		ts, err := p.now64(ctx, client)
		if err != nil {
			p.log.Warn("tail: SELECT now64() failed, falling back to app clock",
				"source_id", source.ID, "error", err)
			return time.Now().UTC()
		}
		return ts
	}
	poll := func(ctx context.Context, from, to time.Time, offset int) ([]map[string]any, bool, error) {
		return p.pollTail(ctx, client, source, source.MetaTSField, filter, from, to, offset)
	}
	return p.pollTailLogs(ctx, source, now, poll, emit, interval, margin)
}

// tailPollFunc reads one page of matching rows in [from, to], oldest first,
// after skipping offset rows. cut reports that more rows may follow.
type tailPollFunc func(ctx context.Context, from, to time.Time, offset int) (rows []map[string]any, cut bool, err error)

func (p *ClickHouseProvider) pollTailLogs(ctx context.Context, source *models.Source, now func(context.Context) time.Time, poll tailPollFunc, emit TailEmitter, interval, margin time.Duration) error {
	tsField := source.MetaTSField
	dedup := newTailDedup()

	sessionStart := now(ctx)
	cursor := sessionStart
	scanUpperBound := sessionStart
	// matchedAt is the upper bound of the last poll that found new rows, and
	// idlePolls counts the polls since. The cursor's lag behind matchedAt is the
	// usual lag of the filter's rows.
	matchedAt := sessionStart
	idlePolls := 0

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	consecutiveFailures := 0
	consecutiveDrains := 0
	draining := false
	// While draining, from stays fixed. Advancing it to the newest timestamp
	// would return the same first page when many rows fit inside the overlap
	// window. OFFSET also makes a batch of rows with identical timestamps
	// progress without requiring a universal tie-break column.
	from := time.Time{}
	offset := 0
	for {
		windowStart := dedup.clamp(tailPollWindowStart(sessionStart, cursor, margin))
		if !draining {
			scanUpperBound = now(ctx)
			usualEnd := scanUpperBound.Add(cursor.Sub(matchedAt))
			from = tailScanStart(windowStart, usualEnd, margin, interval, idlePolls)
			offset = 0
		}
		rows, cut, err := poll(ctx, from, scanUpperBound, offset)
		if err == nil && !draining && len(rows) > 0 && from.After(windowStart) {
			// A match moves the cursor, and rows behind the new window are never
			// read again. Read the whole window before that happens.
			from = windowStart
			rows, cut, err = poll(ctx, from, scanUpperBound, 0)
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			consecutiveFailures++
			p.log.Warn("tail poll failed",
				"source_id", source.ID,
				"consecutive_failures", consecutiveFailures,
				"error", err)
			if consecutiveFailures >= tailMaxConsecutiveFailures {
				return fmt.Errorf("tail poll failed %d times consecutively: %w", consecutiveFailures, err)
			}
		} else {
			consecutiveFailures = 0
			fresh, newest := dedup.process(rows, tsField)
			if !newest.IsZero() && newest.After(cursor) {
				cursor = newest
			}
			dedup.evictBefore(tailPollWindowStart(sessionStart, cursor, margin))
			if len(fresh) > 0 {
				matchedAt, idlePolls = scanUpperBound, 0
				if err := emit(fresh); err != nil {
					return err
				}
			} else {
				idlePolls++
			}

			if cut {
				draining = true
				offset += len(rows)
				consecutiveDrains++
				if consecutiveDrains >= tailMaxConsecutiveDrains {
					// Yield to the ticker, but keep draining and the offset. The next
					// tick resumes this frozen scan instead of starting page one.
					consecutiveDrains = 0
				} else {
					// Still observe cancellation promptly during a drain burst rather
					// than looping straight back into pollTail.
					select {
					case <-ctx.Done():
						return ctx.Err()
					default:
						continue
					}
				}
			} else {
				draining = false
				consecutiveDrains = 0
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// tailPollWindowStart computes the inclusive lower bound of a poll: margin
// behind the cursor, but never before the session started (so a tail never
// re-scans history from before it began).
func tailPollWindowStart(sessionStart, cursor time.Time, margin time.Duration) time.Time {
	windowStart := cursor.Add(-margin)
	if windowStart.Before(sessionStart) {
		return sessionStart
	}
	return windowStart
}

// tailScanStart shortens the window of a poll that follows idlePolls polls
// without a new row. usualEnd is where the filter's newest row would be now, at
// its usual lag. The window's recent part is read every poll and older parts
// less often: every 2nd poll reads back about twice as far, every 4th four
// times. So a session that matches nothing does not reread itself every poll,
// and a row that arrives later than usual is still found, after a delay in
// proportion to how late it is.
func tailScanStart(windowStart, usualEnd time.Time, margin, interval time.Duration, idlePolls int) time.Time {
	if idlePolls == 0 {
		return windowStart
	}
	extra := (margin + 5*interval) << bits.TrailingZeros(uint(idlePolls))
	start := usualEnd.Add(-margin - extra)
	if start.Before(windowStart) {
		return windowStart
	}
	return start
}

// now64 asks ClickHouse for its own current wall-clock time, used to seed the
// tail cursor. Seeding from the server's clock (instead of the app server's
// time.Now()) avoids a gap or backlog at session start when the two clocks
// disagree, and gives subsecond precision that a bare time.Now() truncated
// against a DateTime (not DateTime64) column would otherwise lack.
func (p *ClickHouseProvider) now64(ctx context.Context, client *clickhouse.Client) (time.Time, error) {
	timeout := tailPollTimeoutSeconds
	result, err := client.QueryWithOptions(ctx, "SELECT now64(9, 'UTC') AS ts", clickhouse.QueryOptions{
		TimeoutSeconds: &timeout,
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("query now64: %w", err)
	}
	if len(result.Logs) == 0 {
		return time.Time{}, fmt.Errorf("now64 query returned no rows")
	}
	ts := extractRowTime(result.Logs[0]["ts"])
	if ts.IsZero() {
		return time.Time{}, fmt.Errorf("now64 query returned an unparseable timestamp: %v", result.Logs[0]["ts"])
	}
	return ts, nil
}

// pollTail builds and runs a single poll query for rows at/after the cursor.
// cut reports a page that a limit may have ended before its last row, so the
// next page continues from its offset.
func (p *ClickHouseProvider) pollTail(ctx context.Context, client *clickhouse.Client, source *models.Source, tsField, filter string, cursor, upperBound time.Time, offset int) (rows []map[string]any, cut bool, err error) {
	sql := buildTailPollSQL(source.GetFullTableName(), tsField, filter, cursor, upperBound)

	qb := client.QueryBuilder(source.GetFullTableName(), tailBatchLimit)
	buildResult, err := qb.BuildRawQueryWithLimitPolicy(sql, tailBatchLimit, tailBatchLimit, tailBatchLimit)
	if err != nil {
		return nil, false, fmt.Errorf("build tail query: %w", err)
	}
	if offset > 0 {
		// The query builder owns LIMIT. Append OFFSET after it so a drain page
		// cannot be reset to offset zero when the builder applies its limit.
		buildResult.SQL = fmt.Sprintf("%s OFFSET %d", buildResult.SQL, offset)
	}

	result, err := client.QueryWithOptions(ctx, buildResult.SQL, buildResult.QueryOptions(tailPollTimeoutSeconds))
	if err != nil {
		return nil, false, err
	}
	return result.Logs, result.Stats.Truncation != models.TruncationNone, nil
}

// buildTailPollSQL composes one bounded scan page. Both bounds are emitted as
// nanosecond DateTime64 literals so they compose with DateTime and DateTime64
// timestamp columns via implicit conversion.
func buildTailPollSQL(fullTableName, tsField, filter string, cursor, upperBound time.Time) string {
	cursorLiteral := fmt.Sprintf("toDateTime64('%s', 9, 'UTC')", cursor.UTC().Format("2006-01-02 15:04:05.999999999"))
	upperBoundLiteral := fmt.Sprintf("toDateTime64('%s', 9, 'UTC')", upperBound.UTC().Format("2006-01-02 15:04:05.999999999"))

	var sb strings.Builder
	sb.WriteString("SELECT * FROM ")
	sb.WriteString(fullTableName)
	sb.WriteString(" WHERE `")
	sb.WriteString(tsField)
	sb.WriteString("` >= ")
	sb.WriteString(cursorLiteral)
	sb.WriteString(" AND `")
	sb.WriteString(tsField)
	sb.WriteString("` <= ")
	sb.WriteString(upperBoundLiteral)
	if filter != "" {
		sb.WriteString(" AND (")
		sb.WriteString(filter)
		sb.WriteString(")")
	}
	sb.WriteString(" ORDER BY `")
	sb.WriteString(tsField)
	// Hashing and serializing tuple(*) provide a stable value-based tie-break for
	// rows sharing a timestamp without ordering native JSON or Map values
	// directly. Truly identical rows remain indistinguishable and are
	// intentionally handled by tailDedup's documented limitation.
	sb.WriteString("` ASC, cityHash64(toJSONString(tuple(*))) ASC, toJSONString(tuple(*)) ASC")
	return sb.String()
}

// tailDedup tracks the rows already emitted so a re-fetched boundary timestamp
// (from the inclusive >= cursor window) does not surface a row twice.
type tailDedup struct {
	seen map[tailKey]struct{}
	// floor is where the known rows start. Rows before it were forgotten to
	// keep seen at tailMaxDedupEntries. Zero means that none were.
	floor time.Time
	// newest is the newest timestamp processed.
	newest time.Time
}

// tailKey identifies a row: its timestamp in Unix nanoseconds and a hash of
// its fields.
type tailKey struct {
	ts  int64
	sum uint64
}

func newTailDedup() *tailDedup {
	return &tailDedup{seen: make(map[tailKey]struct{})}
}

// process returns the rows not previously emitted and the newest timestamp
// observed across the whole batch (seen or not), which drives the cursor.
func (d *tailDedup) process(rows []map[string]any, tsField string) (fresh []map[string]any, newest time.Time) {
	for _, row := range rows {
		ts := extractRowTime(row[tsField])
		if ts.After(newest) {
			newest = ts
		}
		// A scan reads forward, so a row at the newest timestamp is new even
		// when the floor has passed it. An older one may have been emitted.
		if ts.Before(d.floor) && ts.Before(d.newest) {
			continue
		}
		if ts.After(d.newest) {
			d.newest = ts
		}
		key := tailDedupKey(row, ts)
		if _, ok := d.seen[key]; ok {
			continue
		}
		if len(d.seen) >= tailMaxDedupEntries {
			d.forgetOldest()
		}
		d.seen[key] = struct{}{}
		fresh = append(fresh, row)
	}
	return fresh, newest
}

// forgetOldest drops the oldest quarter of the keys, and every other key that
// shares the last dropped timestamp, and raises the floor past them. The rest
// moves to a new map, because a map that is deleted from can keep growing.
func (d *tailDedup) forgetOldest() {
	stamps := make([]int64, 0, len(d.seen))
	for key := range d.seen {
		stamps = append(stamps, key.ts)
	}
	slices.Sort(stamps)
	from := stamps[len(stamps)/4] + 1
	d.floor = time.Unix(0, from)
	kept := make(map[tailKey]struct{}, len(stamps))
	for key := range d.seen {
		if key.ts >= from {
			kept[key] = struct{}{}
		}
	}
	d.seen = kept
}

// clamp moves a window start up to the floor.
func (d *tailDedup) clamp(windowStart time.Time) time.Time {
	if windowStart.Before(d.floor) {
		return d.floor
	}
	return windowStart
}

// evictBefore drops dedup keys older than the cursor. Anything older than the
// inclusive poll window cannot reappear, so it is safe to forget.
func (d *tailDedup) evictBefore(cursor time.Time) {
	from := cursor.UnixNano()
	for key := range d.seen {
		if key.ts < from {
			delete(d.seen, key)
		}
	}
}

// tailDedupKey fingerprints a row: the timestamp plus a hash over its sorted
// field/value pairs, so identical rows collide regardless of map ordering.
//
// Inherent limitation: ClickHouse rows have no guaranteed unique identifier
// (no auto-increment, no row UUID). Two genuinely distinct log events that are
// byte-identical across every selected column, including the timestamp down
// to whatever precision the column stores, are indistinguishable from a
// re-fetch of the same row and will only be emitted once. This is expected to
// be rare (it requires a full-row collision, not just a shared timestamp) and
// is documented as a known limitation rather than solved, since fixing it
// would require either a schema change (a mandatory unique row ID column) or
// tracking result-set position, neither of which this stream boundary API
// exposes.
func tailDedupKey(row map[string]any, ts time.Time) tailKey {
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	h := fnv.New64a()
	for _, k := range keys {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = fmt.Fprint(h, row[k])
		_, _ = h.Write([]byte{0})
	}
	return tailKey{ts: ts.UnixNano(), sum: h.Sum64()}
}

// extractRowTime coerces a timestamp column value to time.Time, handling the
// driver's native time.Time as well as the string forms ClickHouse may return.
func extractRowTime(value any) time.Time {
	switch v := value.(type) {
	case time.Time:
		return v
	case *time.Time:
		if v != nil {
			return *v
		}
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
			if parsed, err := time.Parse(layout, v); err == nil {
				return parsed
			}
		}
	}
	return time.Time{}
}
