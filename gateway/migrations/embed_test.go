package migrations

import (
	"io/fs"
	"regexp"
	"strconv"
	"testing"
)

// releasedGaps are the versions no migration has, shipped before this test.
// golang-migrate applies only the versions above the one a database records,
// so a file added later inside a gap never runs on it.
var releasedGaps = map[int]bool{72: true, 73: true, 74: true, 75: true, 76: true}

// releasedHalves are the versions shipped with an up or a down file only,
// before this test.
var releasedHalves = map[int]bool{84: true, 85: true}

var migrationFile = regexp.MustCompile(`^(\d+)_.+\.(up|down)\.sql$`)

// A new migration takes the next version: a gap is a version a later file
// never runs at, and a version taken twice stops the migrations at startup.
func TestMigrationVersionsAreContiguous(t *testing.T) {
	names, err := fs.Glob(FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	files := map[int]map[string]string{}
	last := 0
	for _, name := range names {
		m := migrationFile.FindStringSubmatch(name)
		if m == nil {
			t.Errorf("%s is not named <version>_<title>.up.sql or .down.sql", name)
			continue
		}
		v, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		if files[v] == nil {
			files[v] = map[string]string{}
		}
		if prev, ok := files[v][m[2]]; ok {
			t.Errorf("version %d has two %s files, %s and %s; renumber the newer one", v, m[2], prev, name)
		}
		files[v][m[2]] = name
		last = max(last, v)
	}
	for v := 1; v <= last; v++ {
		switch {
		case releasedGaps[v]:
			if files[v] != nil {
				t.Errorf("version %d is a released gap; give %v the next version, %d", v, files[v], last+1)
			}
		case files[v] == nil:
			t.Errorf("no migration has version %d, below %d; renumber the migrations above it", v, last)
		case len(files[v]) != 2 && !releasedHalves[v]:
			t.Errorf("version %d has %v; it needs an up and a down file", v, files[v])
		}
	}
}
