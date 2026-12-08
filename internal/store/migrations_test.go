package store

import (
	"fmt"
	"os"
	"regexp"
	"testing"
)

var migrationFile = regexp.MustCompile(`^(\d{6})_([a-z0-9_]+)\.(up|down)\.sql$`)

// Each store numbers its own migrations from 000001 with no gap, and every
// version is one up file and one down file with the same name. golang-migrate
// refuses a duplicate version at startup and skips nothing else, so a missing
// down file or a reused number would first show on a live database.
func TestMigrationsArePairedAndSequential(t *testing.T) {
	for _, dir := range []string{"sqlite/migrations", "postgres/migrations"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		type version struct{ up, down string }
		versions := map[string]*version{}
		for _, entry := range entries {
			m := migrationFile.FindStringSubmatch(entry.Name())
			if m == nil {
				t.Errorf("%s/%s: name must be NNNNNN_name.up.sql or NNNNNN_name.down.sql", dir, entry.Name())
				continue
			}
			v := versions[m[1]]
			if v == nil {
				v = &version{}
				versions[m[1]] = v
			}
			side := &v.up
			if m[3] == "down" {
				side = &v.down
			}
			if *side != "" {
				t.Errorf("%s: version %s has two %s files, %s and %s: take the next free number", dir, m[1], m[3], *side, m[2])
			}
			*side = m[2]
		}
		for n := 1; n <= len(versions); n++ {
			number := fmt.Sprintf("%06d", n)
			v := versions[number]
			switch {
			case v == nil:
				t.Errorf("%s: version %s is missing, numbers must have no gap", dir, number)
			case v.up == "" || v.down == "":
				t.Errorf("%s: version %s needs both an up and a down file", dir, number)
			case v.up != v.down:
				t.Errorf("%s: version %s names its files %q and %q", dir, number, v.up, v.down)
			}
		}
	}
}
