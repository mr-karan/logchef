package loki

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestPlanHistogram(t *testing.T) {
	const minute = int64(60_000)
	tests := []struct {
		name       string
		start, end int64
		want       []histogramQuery
	}{
		{"inside one bucket is one instant query at end", 10_000, 50_000, []histogramQuery{
			{instant: true, at: 50_000, width: 40_000, bucket: 0},
		}},
		{"an end on the bucket's boundary stays one bucket", 10_000, minute, []histogramQuery{
			{instant: true, at: minute, width: 50_000, bucket: 0},
		}},
		{"an aligned range is one range query", minute, 4 * minute, []histogramQuery{
			{start: 2 * minute, end: 4 * minute, width: minute},
		}},
		{"leading partial only", 30_000, 3 * minute, []histogramQuery{
			{instant: true, at: minute, width: 30_000, bucket: 0},
			{start: 2 * minute, end: 3 * minute, width: minute},
		}},
		{"trailing partial only", minute, 3*minute + 5_000, []histogramQuery{
			{start: 2 * minute, end: 3 * minute, width: minute},
			{instant: true, at: 3*minute + 5_000, width: 5_000, bucket: 3 * minute},
		}},
		{"two partials and no full bucket", 30_000, minute + 10_000, []histogramQuery{
			{instant: true, at: minute, width: 30_000, bucket: 0},
			{instant: true, at: minute + 10_000, width: 10_000, bucket: minute},
		}},
		{"both partials around full buckets", 15_000, 3*minute + 20_000, []histogramQuery{
			{instant: true, at: minute, width: 45_000, bucket: 0},
			{start: 2 * minute, end: 3 * minute, width: minute},
			{instant: true, at: 3*minute + 20_000, width: 20_000, bucket: 3 * minute},
		}},
		{"an empty range has no request", minute, minute, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := planHistogram(tt.start, tt.end, minute)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("plan\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestParseHistogramWindow(t *testing.T) {
	for window, want := range map[string]time.Duration{"500ms": 500 * time.Millisecond, "30s": 30 * time.Second, "1h30m": 90 * time.Minute, "1d": 24 * time.Hour, "2w": 14 * 24 * time.Hour} {
		if got, err := parseHistogramWindow(window); err != nil || got != want {
			t.Errorf("%s: got %v, %v", window, got, err)
		}
	}
	for _, window := range []string{"0s", "-1m", "1.5d", "1us", "1500us", "abc"} {
		if _, err := parseHistogramWindow(window); err == nil {
			t.Errorf("%s: want an error", window)
		}
	}
}

// slowHistogram runs a histogram over two partial buckets around two full
// ones, whose plan is an instant, a range and an instant query.
func slowHistogram(t *testing.T, loki *slowLoki, groupBy string) (*datasource.HistogramResult, time.Duration, error) {
	t.Helper()
	start, end := timeRange(time.Unix(15, 0), 185*time.Second)
	source := testSource(t, models.LokiConnectionInfo{BaseURL: "http://loki"})
	began := time.Now()
	result, err := loki.provider().Histogram(t.Context(), source, datasource.HistogramRequest{
		Query: `{app="api"}`, Window: "1m", GroupBy: groupBy, StartTime: start, EndTime: end,
	})
	return result, time.Since(began), err
}

func TestHistogramRunsIndependentRequestsTogether(t *testing.T) {
	for _, tt := range []struct {
		groupBy                 string
		sent, series, maxFlight int
	}{
		{"", 3, 1, 3},
		{"app", 7, 2, 4},
	} {
		t.Run("group by "+tt.groupBy, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				loki := &slowLoki{}
				result, elapsed, err := slowHistogram(t, loki, tt.groupBy)
				if err != nil {
					t.Fatal(err)
				}
				var want []datasource.HistogramBucket
				group := ""
				if tt.groupBy != "" {
					group = "api"
				}
				for minute := range int64(4) {
					want = append(want, datasource.HistogramBucket{Bucket: time.Unix(minute*60, 0).UTC(), LogCount: 2, GroupValue: group})
				}
				if !reflect.DeepEqual(result.Data, want) {
					t.Errorf("buckets\n got %+v\nwant %+v", result.Data, want)
				}
				if series := int(elapsed / time.Second); loki.sent != tt.sent || series != tt.series || loki.maxInFlight != tt.maxFlight {
					t.Errorf("%d requests, %d in series, %d at once; want %d, %d, %d", loki.sent, series, loki.maxInFlight, tt.sent, tt.series, tt.maxFlight)
				}
			})
		})
	}
}

// The error is the one that sending the requests in order would return,
// whichever request fails first.
func TestHistogramErrorDoesNotDependOnTiming(t *testing.T) {
	isTopK := func(q url.Values) bool { return strings.HasPrefix(q.Get("query"), "topk") }
	for _, tt := range []struct {
		name            string
		topKDelay       time.Duration
		totalsFail      bool
		topKFails       bool
		want            string
		wait            time.Duration
		sent, cancelled int
	}{
		{"both fail, top groups first", time.Second, true, true, "totals", 2 * time.Second, 4, 0},
		{"both fail, totals first", 3 * time.Second, true, true, "totals", 2 * time.Second, 4, 1},
		{"only top groups fail", time.Second, false, true, "topk", 2 * time.Second, 4, 0},
		{"only totals fail", 3 * time.Second, true, false, "totals", 2 * time.Second, 4, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				loki := &slowLoki{
					delay: func(q url.Values) time.Duration {
						if isTopK(q) {
							return tt.topKDelay
						}
						return 2 * time.Second
					},
					fail: func(q url.Values) (int, string) {
						switch {
						case isTopK(q) && tt.topKFails:
							return 400, "topk"
						case !isTopK(q) && tt.totalsFail:
							return 400, "totals"
						}
						return 0, ""
					},
				}
				_, elapsed, err := slowHistogram(t, loki, "app")
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("error %v, want %q", err, tt.want)
				}
				if elapsed != tt.wait || loki.sent != tt.sent || loki.cancelled != tt.cancelled {
					t.Errorf("%v, %d sent, %d cancelled; want %v, %d, %d", elapsed, loki.sent, loki.cancelled, tt.wait, tt.sent, tt.cancelled)
				}
			})
		})
	}
}
