package datasource

import "testing"

func TestExtractTTLFromCreateQuery(t *testing.T) {
	t.Parallel()
	const table = "CREATE TABLE logs.app (`ts` DateTime) ENGINE = MergeTree ORDER BY ts"
	for _, tc := range []struct{ name, clause, want string }{
		{"no TTL", " SETTINGS index_granularity = 8192", ""},
		{"no settings", " TTL ts + toIntervalDay(30)", "ts + toIntervalDay(30)"},
		{"settings", " TTL toDateTime(ts) + toIntervalDay(30) SETTINGS index_granularity = 8192", "toDateTime(ts) + toIntervalDay(30)"},
		{"settings end in a parenthesis", " TTL ts + toIntervalDay(30) SETTINGS storage_policy = 'x', b = (1)", "ts + toIntervalDay(30)"},
		{"interval literal", " TTL ts + INTERVAL 30 DAY SETTINGS a = 1", "ts + INTERVAL 30 DAY"},
		{"explicit delete", " TTL ts + toIntervalDay(30) DELETE SETTINGS a = 1", "ts + toIntervalDay(30)"},
		{"move, then delete", " TTL ts + toIntervalDay(7) TO VOLUME 'cold', ts + toIntervalDay(30) SETTINGS a = 1", "ts + toIntervalDay(30)"},
		{"delete, then move", " TTL ts + toIntervalDay(30) DELETE, ts + toIntervalDay(7) TO DISK 'cold, (s3)' SETTINGS a = 1", "ts + toIntervalDay(30)"},
		{"moves only", " TTL ts + toIntervalDay(1) TO DISK 'warm', ts + toIntervalDay(7) TO VOLUME 'cold' SETTINGS a = 1", ""},
		{"comma in a call", " TTL if(level = 'debug', ts + toIntervalDay(1), ts + toIntervalDay(30)) SETTINGS a = 1", "if(level = 'debug', ts + toIntervalDay(1), ts + toIntervalDay(30))"},
		{"keyword in a string", " TTL if(level = 'to disk settings', ts, ts + toIntervalDay(30)) SETTINGS a = 1", "if(level = 'to disk settings', ts, ts + toIntervalDay(30))"},
		{"conditional delete", " TTL ts + toIntervalDay(1) DELETE WHERE level = 'debug', ts + toIntervalDay(30) SETTINGS a = 1", "ts + toIntervalDay(1) DELETE WHERE level = 'debug', ts + toIntervalDay(30)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := extractTTLFromCreateQuery(table + tc.clause); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
