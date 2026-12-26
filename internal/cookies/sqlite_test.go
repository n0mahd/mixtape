//go:build unix

package cookies

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const mozCookiesDDL = "CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, lastAccessed INTEGER, creationTime INTEGER, isSecure INTEGER, isHttpOnly INTEGER, inBrowserElement INTEGER DEFAULT 0, sameSite INTEGER DEFAULT 0, rawSameSite INTEGER DEFAULT 0, schemeMap INTEGER DEFAULT 0, CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes));"

func runSQLite3(t *testing.T, dbPath, sql string) bool {
	t.Helper()
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 binary not installed")
		return false
	}
	//nolint:gosec // G204: invoking host sqlite3 test helper with temp db path.
	cmd := exec.CommandContext(context.Background(), bin, dbPath)
	cmd.Stdin = strings.NewReader(sql)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("sqlite3 failed: %v\noutput: %s", runErr, string(out))
	}
	return true
}

func insertMozCookie(name, value, host string) string {
	return fmt.Sprintf(
		"INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('%s', '%s', '%s', '/', 4000000000, 1, 1, 1, 1);",
		name, value, host,
	)
}

func readMozValues(t *testing.T, db *DB) map[string]string {
	t.Helper()
	tbl, err := db.Table("moz_cookies")
	if err != nil {
		t.Fatalf("Table(moz_cookies): %v", err)
	}
	rows, err := db.Rows(tbl)
	if err != nil {
		t.Fatalf("Rows(moz_cookies): %v", err)
	}
	defer ZeroRows(rows)

	nCol := tbl.Col("name")
	vCol := tbl.Col("value")
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		name, ok := r.At(nCol).Text()
		if !ok {
			t.Fatalf("missing name text in row %d", r.RowID)
		}
		val, _ := r.At(vCol).Text()
		out[name] = val
	}
	return out
}

func makeWALSnapshot(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	live := filepath.Join(tmp, "live.sqlite")
	snap := filepath.Join(tmp, "cookies.sqlite")
	big := "replace(hex(zeroblob(3000)), '00', 'ab')"
	sql := fmt.Sprintf(`
PRAGMA journal_mode=WAL;
PRAGMA wal_autocheckpoint=0;
%s
WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1500)
  INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly)
  SELECT 'base' || x, 'v' || x, 'h' || x || '.example.com', '/', 4000000000, 1, 0 FROM c;
INSERT INTO moz_cookies(name, value, host, path) VALUES ('big', %s, 'big.example.com', '/');
PRAGMA wal_checkpoint(TRUNCATE);
%s
%s
.system cp %s %s && cp %s-wal %s-wal
`, mozCookiesDDL, big,
		insertMozCookie("one", "wal-only-value-one", "one.example.com"),
		insertMozCookie("two", "wal-only-value-two", "two.example.com"),
		live, snap, live, snap,
	)
	runSQLite3(t, live, sql)
	if _, err := os.Stat(WALPath(snap)); err != nil {
		t.Fatalf("expected captured WAL at %s: %v", WALPath(snap), err)
	}
	return snap
}

type walFrameMeta struct {
	offset int
	page   uint32
	commit uint32
}

func parseWALFrames(wal []byte) []walFrameMeta {
	pageSize := int(binary.BigEndian.Uint32(wal[8:12]))
	out := make([]walFrameMeta, 0)
	at := 32
	for at+24+pageSize <= len(wal) {
		pg := binary.BigEndian.Uint32(wal[at : at+4])
		commit := binary.BigEndian.Uint32(wal[at+4 : at+8])
		out = append(out, walFrameMeta{offset: at, page: pg, commit: commit})
		at += 24 + pageSize
	}
	return out
}

func TestVarintsReadAsSQLiteWritesThem(t *testing.T) {
	v, n, ok := readVarint([]byte{0x05}, 0)
	if !ok || v != 5 || n != 1 {
		t.Fatalf("got (%d, %d, %v), want (5, 1, true)", v, n, ok)
	}
	v, n, ok = readVarint([]byte{0x81, 0x00}, 0)
	if !ok || v != 128 || n != 2 {
		t.Fatalf("got (%d, %d, %v), want (128, 2, true)", v, n, ok)
	}
	v, n, ok = readVarint([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, 0)
	if !ok || v != ^uint64(0) || n != 9 {
		t.Fatalf("got (%d, %d, %v), want (MaxUint64, 9, true)", v, n, ok)
	}
	if _, _, ok = readVarint([]byte{0x81}, 0); ok {
		t.Fatal("expected truncated varint to fail")
	}
}

func TestColumnListsParse(t *testing.T) {
	cols, rowid, ok := ParseCreateTableColumns(
		`CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, "originAttributes" TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes))`,
	)
	if !ok || !slices.Equal(cols, []string{"id", "originattributes", "name", "value"}) || rowid != 0 {
		t.Fatalf("unexpected parse: cols=%v rowid=%d ok=%v", cols, rowid, ok)
	}

	cols, rowid, ok = ParseCreateTableColumns(
		`CREATE TABLE cookies(creation_utc INTEGER NOT NULL,host_key TEXT NOT NULL,[top frame] TEXT DEFAULT 'a,b',value TEXT, UNIQUE (host_key, name), PRIMARY KEY(creation_utc))`,
	)
	if !ok || !slices.Equal(cols, []string{"creation_utc", "host_key", "top frame", "value"}) || rowid != -1 {
		t.Fatalf("unexpected parse: cols=%v rowid=%d ok=%v", cols, rowid, ok)
	}

	if _, _, ok = ParseCreateTableColumns(`CREATE TABLE t (a TEXT PRIMARY KEY, b) WITHOUT ROWID`); ok {
		t.Fatal("WITHOUT ROWID should be rejected")
	}
	_, rowid, ok = ParseCreateTableColumns(`CREATE TABLE t(a integer primary key desc, b)`)
	if !ok || rowid != -1 {
		t.Fatalf("INTEGER PRIMARY KEY DESC must not be treated as rowid alias: rowid=%d ok=%v", rowid, ok)
	}
}

func TestParseCreateTableColumnsConstraintWordBoundary(t *testing.T) {
	tests := []struct {
		name      string
		ddl       string
		wantCols  []string
		wantRowID int
	}{
		{
			name:      "check without space before paren",
			ddl:       `CREATE TABLE t (x INTEGER, CHECK(x > 0))`,
			wantCols:  []string{"x"},
			wantRowID: -1,
		},
		{
			name:      "check with space before paren",
			ddl:       `CREATE TABLE t (x INTEGER, CHECK (x > 0))`,
			wantCols:  []string{"x"},
			wantRowID: -1,
		},
		{
			name:      "unique without space before paren",
			ddl:       `CREATE TABLE t (a TEXT, b TEXT, UNIQUE(a, b))`,
			wantCols:  []string{"a", "b"},
			wantRowID: -1,
		},
		{
			name:      "unique with space before paren",
			ddl:       `CREATE TABLE t (a TEXT, b TEXT, UNIQUE (a, b))`,
			wantCols:  []string{"a", "b"},
			wantRowID: -1,
		},
		{
			name:      "primary key without space before paren",
			ddl:       `CREATE TABLE t (a INTEGER, b INTEGER, PRIMARY KEY(a, b))`,
			wantCols:  []string{"a", "b"},
			wantRowID: -1,
		},
		{
			name:      "primary key with space before paren",
			ddl:       `CREATE TABLE t (a INTEGER, PRIMARY KEY (a))`,
			wantCols:  []string{"a"},
			wantRowID: -1,
		},
		{
			name:      "foreign key without space before paren",
			ddl:       `CREATE TABLE t (a INTEGER, FOREIGN KEY(a) REFERENCES b(id))`,
			wantCols:  []string{"a"},
			wantRowID: -1,
		},
		{
			name:      "foreign key with space before paren",
			ddl:       `CREATE TABLE t (a INTEGER, FOREIGN KEY (a) REFERENCES b(id))`,
			wantCols:  []string{"a"},
			wantRowID: -1,
		},
		{
			name:      "named constraint with unquoted name",
			ddl:       `CREATE TABLE t (a INTEGER, CONSTRAINT chk_a CHECK(a > 0))`,
			wantCols:  []string{"a"},
			wantRowID: -1,
		},
		{
			name:      "named constraint with quoted name",
			ddl:       `CREATE TABLE t (a INTEGER, CONSTRAINT "chk" UNIQUE(a))`,
			wantCols:  []string{"a"},
			wantRowID: -1,
		},
		{
			name:      "multiline and tabbed multi-word constraints",
			ddl:       "CREATE TABLE t (a INTEGER, b INTEGER, PRIMARY\n\tKEY(a), FOREIGN\tKEY (b) REFERENCES other(id))",
			wantCols:  []string{"a", "b"},
			wantRowID: -1,
		},
		{
			name:      "lookalike unquoted columns are preserved",
			ddl:       `CREATE TABLE t (checked INTEGER, checksum TEXT, check_in INTEGER, check1 TEXT, check$flag INTEGER, unique_id TEXT, uniqueness REAL, constraint_name TEXT, primary_key TEXT, foreign_key TEXT)`,
			wantCols:  []string{"checked", "checksum", "check_in", "check1", "check$flag", "unique_id", "uniqueness", "constraint_name", "primary_key", "foreign_key"},
			wantRowID: -1,
		},
		{
			name:      "quoted keyword column names are preserved",
			ddl:       "CREATE TABLE t (\"check\" INTEGER, `unique` TEXT, [constraint] TEXT)",
			wantCols:  []string{"check", "unique", "constraint"},
			wantRowID: -1,
		},
		{
			name: "rowidCol index preserved after lookalike columns",
			ddl: `CREATE TABLE t (
				checked INTEGER,
				checksum TEXT,
				check_in INTEGER,
				unique_id TEXT,
				uniqueness REAL,
				constraint_name TEXT,
				primary_key TEXT,
				foreign_key TEXT,
				id INTEGER PRIMARY KEY,
				CHECK(checked >= 0),
				CHECK (check_in >= 0),
				UNIQUE(unique_id),
				UNIQUE (checksum, primary_key),
				CONSTRAINT chk_id CHECK(id > 0),
				CONSTRAINT "u_fk" UNIQUE(foreign_key),
				FOREIGN KEY(id) REFERENCES parent(id)
			)`,
			wantCols: []string{
				"checked",
				"checksum",
				"check_in",
				"unique_id",
				"uniqueness",
				"constraint_name",
				"primary_key",
				"foreign_key",
				"id",
			},
			wantRowID: 8,
		},
		{
			name:      "constraint before integer primary key does not shift rowidCol",
			ddl:       `CREATE TABLE t (checked INTEGER, CHECK(checked >= 0), id INTEGER PRIMARY KEY)`,
			wantCols:  []string{"checked", "id"},
			wantRowID: 1,
		},
		{
			name:      "utf8 lookalike columns are preserved",
			ddl:       "CREATE TABLE t (checké INTEGER, uniqué TEXT, id INTEGER PRIMARY KEY)",
			wantCols:  []string{"checké", "uniqué", "id"},
			wantRowID: 2,
		},
		{
			name:      "unicode whitespace after constraint keyword still skipped",
			ddl:       "CREATE TABLE t (checké INTEGER, CHECK\u00a0(checké > 0), id INTEGER PRIMARY KEY)",
			wantCols:  []string{"checké", "id"},
			wantRowID: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cols, rowid, ok := ParseCreateTableColumns(tc.ddl)
			if !ok {
				t.Fatalf("ParseCreateTableColumns returned ok=false")
			}
			if !slices.Equal(cols, tc.wantCols) {
				t.Fatalf("cols = %v, want %v", cols, tc.wantCols)
			}
			if rowid != tc.wantRowID {
				t.Fatalf("rowidCol = %d, want %d", rowid, tc.wantRowID)
			}
		})
	}
}

func TestWALChecksumsFollowSpec(t *testing.T) {
	s0, s1 := walChecksum(false, []byte{1, 0, 0, 0, 2, 0, 0, 0}, 0, 0)
	if s0 != 1 || s1 != 3 {
		t.Fatalf("le checksum: got (%d, %d), want (1, 3)", s0, s1)
	}
	s0, s1 = walChecksum(true, []byte{0, 0, 0, 1, 0, 0, 0, 2}, 0, 0)
	if s0 != 1 || s1 != 3 {
		t.Fatalf("be checksum: got (%d, %d), want (1, 3)", s0, s1)
	}
	s0, s1 = walChecksum(true, []byte{0, 0, 0, 1, 0, 0, 0, 2}, 1, 3)
	if s0 != 5 || s1 != 10 {
		t.Fatalf("be chained checksum: got (%d, %d), want (5, 10)", s0, s1)
	}
}

func TestValuesNeverShowTheirBytes(t *testing.T) {
	v := Value{Kind: ValueText, data: []byte("not-a-real-secret")}
	if got := v.String(); got != "Text(17 bytes)" {
		t.Fatalf("Value.String() = %q, want %q", got, "Text(17 bytes)")
	}
	if strings.Contains(fmt.Sprintf("%#v", v), "not-a-real-secret") {
		t.Fatal("GoString leaked secret value")
	}
	v.Zero()
	if len(v.Bytes()) != 0 {
		t.Fatal("Value.Zero() did not clear bytes")
	}
}

func TestRowsComeFromMainFileAndWAL(t *testing.T) {
	snap := makeWALSnapshot(t)
	db, err := OpenSQLite(snap)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	v := readMozValues(t, db)
	db.Close()

	if len(v) != 1503 {
		t.Fatalf("got %d rows, want 1503", len(v))
	}
	if v["base1"] != "v1" || v["base1500"] != "v1500" {
		t.Fatalf("unexpected base rows: base1=%q base1500=%q", v["base1"], v["base1500"])
	}
	if v["one"] != "wal-only-value-one" || v["two"] != "wal-only-value-two" {
		t.Fatalf("missing WAL rows: one=%q two=%q", v["one"], v["two"])
	}
	if len(v["big"]) != 6000 {
		t.Fatalf("overflow value len=%d, want 6000", len(v["big"]))
	}
	for i := range len(v["big"]) {
		if v["big"][i] != 'a' && v["big"][i] != 'b' {
			t.Fatalf("unexpected byte %q at %d in overflow value", v["big"][i], i)
		}
	}

	if rmErr := os.Remove(WALPath(snap)); rmErr != nil {
		t.Fatalf("remove WAL: %v", rmErr)
	}
	db2, err := OpenSQLite(snap)
	if err != nil {
		t.Fatalf("OpenSQLite without WAL: %v", err)
	}
	defer db2.Close()
	v2 := readMozValues(t, db2)
	if len(v2) != 1501 {
		t.Fatalf("without WAL got %d rows, want 1501", len(v2))
	}
	if _, ok := v2["one"]; ok {
		t.Fatal("row 'one' should not exist without WAL")
	}
	if _, ok := v2["two"]; ok {
		t.Fatal("row 'two' should not exist without WAL")
	}
}

func TestTrailingUncommittedWALTransactionLeftOut(t *testing.T) {
	snap := makeWALSnapshot(t)
	walFile := WALPath(snap)
	//nolint:gosec // G304: test temp-dir WAL file created by makeWALSnapshot.
	wal, err := os.ReadFile(walFile)
	if err != nil {
		t.Fatalf("read WAL: %v", err)
	}
	all := parseWALFrames(wal)
	if len(all) == 0 {
		t.Fatal("expected at least one WAL frame")
	}
	last := all[len(all)-1]
	if last.commit == 0 {
		t.Fatal("expected last frame to be a commit frame")
	}

	// Clear commit size on the final frame and recompute cumulative checksums.
	binary.BigEndian.PutUint32(wal[last.offset+4:last.offset+8], 0)
	bigEndian := wal[3] == 0x83
	pageSize := int(binary.BigEndian.Uint32(wal[8:12]))
	s0, s1 := walChecksum(bigEndian, wal[:24], 0, 0)
	for _, f := range all {
		s0, s1 = walChecksum(bigEndian, wal[f.offset:f.offset+8], s0, s1)
		s0, s1 = walChecksum(bigEndian, wal[f.offset+24:f.offset+24+pageSize], s0, s1)
		binary.BigEndian.PutUint32(wal[f.offset+16:f.offset+20], s0)
		binary.BigEndian.PutUint32(wal[f.offset+20:f.offset+24], s1)
	}
	//nolint:gosec // G703: test temp-dir WAL file created by makeWALSnapshot.
	if writeErr := os.WriteFile(walFile, wal, 0o600); writeErr != nil {
		t.Fatalf("write WAL: %v", writeErr)
	}

	db, err := OpenSQLite(snap)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer db.Close()
	v := readMozValues(t, db)
	if v["one"] != "wal-only-value-one" {
		t.Fatalf("expected committed tx 'one', got %q", v["one"])
	}
	if _, ok := v["two"]; ok {
		t.Fatal("uncommitted tx 'two' must not be read")
	}
}

func TestWALBadChecksumEndsWAL(t *testing.T) {
	snap := makeWALSnapshot(t)
	walFile := WALPath(snap)
	//nolint:gosec // G304: test temp-dir WAL file created by makeWALSnapshot.
	wal, err := os.ReadFile(walFile)
	if err != nil {
		t.Fatalf("read WAL: %v", err)
	}
	all := parseWALFrames(wal)
	var commits []int
	for i, f := range all {
		if f.commit > 0 {
			commits = append(commits, i)
		}
	}
	if len(commits) != 2 {
		t.Fatalf("expected 2 commit frames, got %d", len(commits))
	}

	// Damage first frame of second transaction.
	badFrame := all[commits[0]+1]
	wal[badFrame.offset+24+100] ^= 0xff
	//nolint:gosec // G703: test temp-dir WAL file created by makeWALSnapshot.
	if writeErr := os.WriteFile(walFile, wal, 0o600); writeErr != nil {
		t.Fatalf("write WAL: %v", writeErr)
	}
	db, err := OpenSQLite(snap)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	v := readMozValues(t, db)
	db.Close()
	if v["one"] != "wal-only-value-one" {
		t.Fatalf("expected tx 'one', got %q", v["one"])
	}
	if _, ok := v["two"]; ok {
		t.Fatal("corrupted tx 'two' must not be read")
	}

	// Damage WAL header checksum -> entire WAL ignored.
	wal[24] ^= 0xff
	//nolint:gosec // G703: test temp-dir WAL file created by makeWALSnapshot.
	if writeErr := os.WriteFile(walFile, wal, 0o600); writeErr != nil {
		t.Fatalf("write WAL: %v", writeErr)
	}
	db2, err := OpenSQLite(snap)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer db2.Close()
	v2 := readMozValues(t, db2)
	if _, ok := v2["one"]; ok {
		t.Fatal("damaged WAL header should ignore entire WAL")
	}
	if len(v2) != 1501 {
		t.Fatalf("expected 1501 base rows, got %d", len(v2))
	}
}

func TestShortRowsRowIDsAndRefusals(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "t.sqlite")
	sql := fmt.Sprintf(`
%s
%s
ALTER TABLE moz_cookies ADD COLUMN isPartitionedAttributeSet INTEGER DEFAULT 0;
INSERT INTO moz_cookies(id, name, value, host, path, isPartitionedAttributeSet)
  VALUES (77, 'after', 'x', 'b.example.com', '/', 1);
CREATE TABLE "quoted name" ("a b" TEXT, [c] INTEGER);
INSERT INTO "quoted name" VALUES ('x', 3);
CREATE TABLE norow (k TEXT PRIMARY KEY, v TEXT) WITHOUT ROWID;
`, mozCookiesDDL, insertMozCookie("before", "y", "a.example.com"))
	runSQLite3(t, dbPath, sql)

	db, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer db.Close()

	tbl, err := db.Table("moz_cookies")
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	if tbl.RowIDColumn != 0 {
		t.Fatalf("RowIDColumn=%d, want 0", tbl.RowIDColumn)
	}
	rows, err := db.Rows(tbl)
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer ZeroRows(rows)

	idCol := tbl.Col("id")
	flagCol := tbl.Col("isPartitionedAttributeSet")
	nameCol := tbl.Col("name")
	var beforeRow, afterRow *Row
	for i := range rows {
		nm, _ := rows[i].At(nameCol).Text()
		switch nm {
		case "before":
			beforeRow = &rows[i]
		case "after":
			afterRow = &rows[i]
		}
	}
	if beforeRow == nil || afterRow == nil {
		t.Fatalf("missing expected rows: before=%v after=%v", beforeRow != nil, afterRow != nil)
	}
	if beforeRow.At(flagCol).Kind != ValueNull {
		t.Fatalf("short row missing column should be Null, got %v", beforeRow.At(flagCol))
	}
	if fv, ok := afterRow.At(flagCol).Int(); !ok || fv != 1 {
		t.Fatalf("after flag=%d ok=%v, want 1", fv, ok)
	}
	if iv, ok := afterRow.At(idCol).Int(); !ok || iv != 77 {
		t.Fatalf("after id=%d ok=%v, want 77", iv, ok)
	}
	if iv, ok := beforeRow.At(idCol).Int(); !ok || iv != beforeRow.RowID {
		t.Fatalf("before id=%d != rowid=%d", iv, beforeRow.RowID)
	}

	q, err := db.Table("QUOTED NAME")
	if err != nil {
		t.Fatalf("Table(QUOTED NAME): %v", err)
	}
	if !slices.Equal(q.Columns, []string{"a b", "c"}) {
		t.Fatalf("quoted cols=%v", q.Columns)
	}
	qRows, err := db.Rows(q)
	if err != nil {
		t.Fatalf("Rows(quoted): %v", err)
	}
	defer ZeroRows(qRows)
	if cv, ok := qRows[0].At(q.Col("c")).Int(); !ok || cv != 3 {
		t.Fatalf("quoted c=%d ok=%v, want 3", cv, ok)
	}

	var sqlErr *SQLError
	if _, err = db.Table("norow"); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrWithoutRowid {
		t.Fatalf("expected WithoutRowid error, got %v", err)
	}
	if _, err = db.Table("nothing"); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrNoTable {
		t.Fatalf("expected NoTable error, got %v", err)
	}
	if _, err = OpenSQLite(filepath.Join(tmp, "missing.sqlite")); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrMissing {
		t.Fatalf("expected Missing error, got %v", err)
	}

	junk := filepath.Join(tmp, "junk.sqlite")
	if writeErr := os.WriteFile(junk, bytes.Repeat([]byte{7}, 4096), 0o600); writeErr != nil {
		t.Fatalf("write junk: %v", writeErr)
	}
	if _, err = OpenSQLite(junk); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrCorrupt {
		t.Fatalf("expected Corrupt error, got %v", err)
	}
}

func TestReadingNeverWritesOrLocks(t *testing.T) {
	snap := makeWALSnapshot(t)
	dir := filepath.Dir(snap)

	snapshotDir := func() map[string][]byte {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		m := make(map[string][]byte, len(entries))
		for _, e := range entries {
			//nolint:gosec // G304: test temp-dir snapshot entries.
			data, readErr := os.ReadFile(filepath.Join(dir, e.Name()))
			if readErr != nil {
				t.Fatalf("ReadFile %s: %v", e.Name(), readErr)
			}
			m[e.Name()] = data
		}
		return m
	}

	before := snapshotDir()
	db, err := OpenSQLite(snap)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	_ = readMozValues(t, db)
	db.Close()
	after := snapshotDir()

	if len(before) != len(after) {
		t.Fatalf("dir file count changed: before=%d after=%d", len(before), len(after))
	}
	for name, bData := range before {
		aData, ok := after[name]
		if !ok || !bytes.Equal(bData, aData) {
			t.Fatalf("file %s changed or disappeared during read-only open", name)
		}
	}
}

func TestFirefoxCookiesReadWithAttributes(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "cookies.sqlite")
	sql := fmt.Sprintf(`
%s
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite)
  VALUES ('sid', 'firefox-value-not-real', '.example.com', '/app', 1767225600000, 1, 1, 2, 2);
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite)
  VALUES ('host', 'h', 'www.example.com', '/', 0, 0, 0, 0, 0);
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite, originAttributes)
  VALUES ('contained', 'c', 'example.com', '/', 4000000000, 1, 0, 1, 1, '^userContextId=1');
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly)
  VALUES ('ip', 'i', '127.0.0.1', '/', 4000000000, 0, 0);
PRAGMA user_version = 16;
`, mozCookiesDDL)
	runSQLite3(t, dbPath, sql)

	h, err := ReadFirefox(dbPath)
	if err != nil {
		t.Fatalf("ReadFirefox: %v", err)
	}
	defer h.Zero()

	if h.Schema != 16 {
		t.Fatalf("schema=%d, want 16", h.Schema)
	}
	if h.Skipped != 2 {
		t.Fatalf("skipped=%d, want 2", h.Skipped)
	}
	if len(h.Cookies) != 2 {
		t.Fatalf("cookies=%d, want 2", len(h.Cookies))
	}

	var sid, host *Cookie
	for _, c := range h.Cookies {
		switch c.Meta.Key.Name {
		case "sid":
			sid = c
		case "host":
			host = c
		}
	}
	if sid == nil || host == nil {
		t.Fatalf("missing expected cookies: sid=%v host=%v", sid != nil, host != nil)
	}
	if sid.Meta.Key.Domain != "example.com" || sid.Meta.Key.Path != "/app" {
		t.Fatalf("unexpected sid key: %+v", sid.Meta.Key)
	}
	if sid.Meta.HostOnly || !sid.Meta.Secure || !sid.Meta.HTTPOnly {
		t.Fatalf("unexpected sid flags: %+v", sid.Meta)
	}
	if sid.Meta.SameSite != SameSiteStrict {
		t.Fatalf("sid SameSite=%v, want Strict", sid.Meta.SameSite)
	}
	if sid.Meta.Expires == nil || *sid.Meta.Expires != 1_767_225_600 {
		t.Fatalf("sid Expires=%v, want 1767225600", sid.Meta.Expires)
	}
	if string(sid.Value.Bytes()) != "firefox-value-not-real" || sid.Len != len("firefox-value-not-real") {
		t.Fatalf("unexpected sid value/len")
	}
	if !host.Meta.HostOnly || host.Meta.Expires != nil || host.Meta.SameSite != SameSiteUnspecified {
		t.Fatalf("unexpected host cookie meta: %+v", host.Meta)
	}
}

func encodeVarintTest(v uint64) []byte {
	groups := []byte{byte(v & 0x7f)}
	v >>= 7
	for v > 0 {
		groups = append(groups, 0x80|byte(v&0x7f))
		v >>= 7
	}
	slices.Reverse(groups)
	return groups
}

func claimsHugeCellDB(next uint32) []byte {
	total := uint64(103 + 1020*257_000)
	main := make([]byte, 1024)
	copy(main[:16], "SQLite format 3\x00")
	binary.BigEndian.PutUint16(main[16:18], 1024)
	main[18] = 1
	main[19] = 1
	main[21] = 64
	main[22] = 32
	main[23] = 32
	for _, at := range [4]int{24, 28, 56, 92} {
		binary.BigEndian.PutUint32(main[at:at+4], 1)
	}
	at := uint16(120)
	main[100] = 0x0D
	binary.BigEndian.PutUint16(main[103:105], 1)
	binary.BigEndian.PutUint16(main[105:107], at)
	binary.BigEndian.PutUint16(main[108:110], at)

	var cell []byte
	cell = append(cell, encodeVarintTest(total)...)
	cell = append(cell, encodeVarintTest(1)...)
	cell = append(cell, make([]byte, 103)...)
	var nb [4]byte
	binary.BigEndian.PutUint32(nb[:], next)
	cell = append(cell, nb[:]...)
	copy(main[at:], cell)
	return main
}

func TestTinyDatabaseClaimingHugeCellRefusedWithoutReserving(t *testing.T) {
	db1, err := OpenSQLiteFromBytes(claimsHugeCellDB(2), nil)
	if err != nil {
		t.Fatalf("OpenSQLiteFromBytes: %v", err)
	}
	defer db1.Close()
	var sqlErr *SQLError
	if _, err = db1.Table("moz_cookies"); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrCorrupt || sqlErr.Detail != "an overflow page is missing" {
		t.Fatalf("expected missing overflow page error, got %v", err)
	}

	db2, err := OpenSQLiteFromBytes(claimsHugeCellDB(1), nil)
	if err != nil {
		t.Fatalf("OpenSQLiteFromBytes: %v", err)
	}
	defer db2.Close()
	if _, err = db2.Table("moz_cookies"); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrCorrupt || sqlErr.Detail != "an overflow chain breaks or loops" {
		t.Fatalf("expected overflow loop error, got %v", err)
	}
}

func TestOpenSQLiteRefusesSymlinkAndFIFO(t *testing.T) {
	tmp := t.TempDir()
	realDB := filepath.Join(tmp, "real.sqlite")
	runSQLite3(t, realDB, mozCookiesDDL)

	linkDB := filepath.Join(tmp, "link.sqlite")
	if err := os.Symlink(realDB, linkDB); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	var sqlErr *SQLError
	if _, err := OpenSQLite(linkDB); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrIO {
		t.Fatalf("expected symlink refusal SQLErrIO, got %v", err)
	}

	fifoPath := filepath.Join(tmp, "pipe.sqlite")
	if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	if _, err := OpenSQLite(fifoPath); !errors.As(err, &sqlErr) || sqlErr.Kind != SQLErrIO {
		t.Fatalf("expected FIFO refusal SQLErrIO without blocking, got %v", err)
	}
}

func TestDBCloseWipesMemoryBuffers(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "secret.sqlite")
	runSQLite3(t, dbPath, mozCookiesDDL+insertMozCookie("tok", "super-secret-value-1234", "example.com"))

	db, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	backing := db.main
	if !bytes.Contains(backing, []byte("super-secret-value-1234")) {
		t.Fatal("expected secret value in raw SQLite page buffer before Close")
	}
	db.Close()
	if bytes.Contains(backing, []byte("super-secret-value-1234")) {
		t.Fatal("DB.Close() failed to zero backing page buffer")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("non-zero byte 0x%02x at %d after DB.Close()", b, i)
		}
	}
}
