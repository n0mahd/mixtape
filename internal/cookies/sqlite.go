//go:build unix

package cookies

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// MaxSQLiteFile is the largest database or WAL file read (256 MiB).
	MaxSQLiteFile      int64 = 256 << 20
	maxBTreeDepth            = 64
	walHeaderSize            = 32
	walFrameHeaderSize       = 24
)

// SQLErrorKind classifies why a SQLite database could not be read.
type SQLErrorKind uint8

const (
	// SQLErrMissing means the database file does not exist.
	SQLErrMissing SQLErrorKind = iota
	// SQLErrIO means reading the database failed (permissions, symlink, FIFO, I/O).
	SQLErrIO
	// SQLErrTooBig means the database or WAL exceeds MaxSQLiteFile.
	SQLErrTooBig
	// SQLErrBusy means the database or WAL kept changing across retries.
	SQLErrBusy
	// SQLErrCorrupt means the file is not a valid SQLite database or is damaged.
	SQLErrCorrupt
	// SQLErrNoTable means the requested table does not exist in sqlite_schema.
	SQLErrNoTable
	// SQLErrWithoutRowid means the requested table is WITHOUT ROWID.
	SQLErrWithoutRowid
)

// SQLError describes why a database could not be read. It never carries database values.
type SQLError struct {
	Kind   SQLErrorKind
	Detail string
}

// Error implements error without exposing any database contents.
func (e *SQLError) Error() string {
	switch e.Kind {
	case SQLErrMissing:
		return "the file isn't there"
	case SQLErrIO:
		return fmt.Sprintf("it couldn't be read (%s)", e.Detail)
	case SQLErrTooBig:
		return fmt.Sprintf("it is over %d MiB", MaxSQLiteFile>>20)
	case SQLErrBusy:
		return "it kept changing while it was read"
	case SQLErrCorrupt:
		return fmt.Sprintf("it isn't a readable SQLite database (%s)", e.Detail)
	case SQLErrNoTable:
		return fmt.Sprintf("it has no %s table", e.Detail)
	case SQLErrWithoutRowid:
		return fmt.Sprintf("its %s table is WITHOUT ROWID", e.Detail)
	default:
		return "database read failed"
	}
}

// ValueKind discriminates SQLite column values.
type ValueKind uint8

const (
	// ValueNull is SQL NULL.
	ValueNull ValueKind = iota
	// ValueInt is a signed 64-bit integer.
	ValueInt
	// ValueReal is an IEEE-754 float64.
	ValueReal
	// ValueText is a UTF-8 text byte buffer (zeroed on Zero()).
	ValueText
	// ValueBlob is a binary byte buffer (zeroed on Zero()).
	ValueBlob
)

// Value holds one SQLite record column value. Text and blob buffers must be
// wiped via Zero() (or Row.Zero()) when no longer needed.
type Value struct {
	Kind    ValueKind
	IntVal  int64
	RealVal float64
	data    []byte
}

// String redacts text and blob bytes so cookie values never appear in logs.
func (v Value) String() string {
	switch v.Kind {
	case ValueNull:
		return "Null"
	case ValueInt:
		return fmt.Sprintf("Int(%d)", v.IntVal)
	case ValueReal:
		return fmt.Sprintf("Real(%g)", v.RealVal)
	case ValueText:
		return fmt.Sprintf("Text(%d bytes)", len(v.data))
	case ValueBlob:
		return fmt.Sprintf("Blob(%d bytes)", len(v.data))
	default:
		return "Unknown"
	}
}

// GoString redacts text and blob bytes in %#v formatting.
func (v Value) GoString() string {
	return v.String()
}

// Int returns an integer value (or truncated real), else (0, false).
func (v Value) Int() (int64, bool) {
	switch v.Kind {
	case ValueInt:
		return v.IntVal, true
	case ValueReal:
		return int64(v.RealVal), true
	case ValueNull, ValueText, ValueBlob:
		return 0, false
	default:
		return 0, false
	}
}

// Bytes returns the underlying text or blob bytes, or nil for other types.
func (v Value) Bytes() []byte {
	switch v.Kind {
	case ValueText, ValueBlob:
		return v.data
	case ValueNull, ValueInt, ValueReal:
		return nil
	default:
		return nil
	}
}

// Text returns the value as a UTF-8 string when it is text or valid-UTF-8 blob.
func (v Value) Text() (string, bool) {
	switch v.Kind {
	case ValueText, ValueBlob:
		if utf8.Valid(v.data) {
			return string(v.data), true
		}
		return "", false
	case ValueNull, ValueInt, ValueReal:
		return "", false
	default:
		return "", false
	}
}

// Zero wipes text or blob bytes in memory.
func (v *Value) Zero() {
	if v == nil {
		return
	}
	clear(v.data)
	v.data = nil
}

// Table describes a SQLite table's root page and columns from sqlite_schema.
type Table struct {
	Name        string
	Root        uint32
	Columns     []string
	RowIDColumn int // -1 when no INTEGER PRIMARY KEY alias exists
}

// Col returns the 0-based index of column (case-insensitive), or -1 if absent.
func (t Table) Col(column string) int {
	c := strings.ToLower(column)
	for i, n := range t.Columns {
		if n == c {
			return i
		}
	}
	return -1
}

// Row is one table row: its rowid and column values.
type Row struct {
	RowID  int64
	Values []Value
}

// At returns the value at col, or ValueNull if col is negative or out of bounds.
func (r Row) At(col int) Value {
	if col < 0 || col >= len(r.Values) {
		return Value{Kind: ValueNull}
	}
	return r.Values[col]
}

// Zero wipes all text and blob buffers in the row.
func (r *Row) Zero() {
	if r == nil {
		return
	}
	for i := range r.Values {
		r.Values[i].Zero()
	}
	r.Values = nil
}

// ZeroRows wipes every text and blob buffer across rows.
func ZeroRows(rows []Row) {
	for i := range rows {
		rows[i].Zero()
	}
}

type sqlCell struct {
	rowid   int64
	payload []byte
}

func zeroCells(cells []sqlCell) {
	for i := range cells {
		clear(cells[i].payload)
		cells[i].payload = nil
	}
}

// DB is a read-only SQLite database snapshot in memory with committed WAL frames overlaid.
// Call Close() when done to zero all database and WAL pages in memory.
type DB struct {
	main     []byte
	wal      []byte
	overlay  map[uint32]int
	pageSize int
	usable   int
	pages    uint32
}

// String redacts DB internals so database contents are never formatted.
func (db *DB) String() string {
	if db == nil {
		return "DB(<nil>)"
	}
	return fmt.Sprintf("DB{page_size=%d pages=%d wal_frames=%d}", db.pageSize, db.pages, len(db.overlay))
}

// Close zeroes the in-memory database and WAL byte buffers.
func (db *DB) Close() {
	if db == nil {
		return
	}
	clear(db.main)
	clear(db.wal)
	db.main = nil
	db.wal = nil
	db.overlay = nil
}

// WALPath returns the -wal companion path for dbPath.
func WALPath(dbPath string) string {
	return dbPath + "-wal"
}

func journalPath(dbPath string) string {
	return dbPath + "-journal"
}

type fileStamp struct {
	exists  bool
	size    int64
	modNano int64
}

func lstatStamp(path string) fileStamp {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fileStamp{}
	}
	return fileStamp{
		exists:  true,
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}
}

// readCappedRegular reads path via safefs.ReadBoundedRegular (refusing symlinks, FIFOs,
// and files > MaxSQLiteFile). Returns (nil, false, nil) if the file does not exist.
func readCappedRegular(path string) ([]byte, bool, error) {
	data, err := safefs.ReadBoundedRegular(path, MaxSQLiteFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		if errors.Is(err, safefs.ErrTooLarge) {
			return nil, false, &SQLError{Kind: SQLErrTooBig}
		}
		return nil, false, &SQLError{Kind: SQLErrIO, Detail: err.Error()}
	}
	return data, true, nil
}

func be16(b []byte, at int) (uint16, bool) {
	if at < 0 || at+2 > len(b) {
		return 0, false
	}
	return binary.BigEndian.Uint16(b[at : at+2]), true
}

func be32(b []byte, at int) (uint32, bool) {
	if at < 0 || at+4 > len(b) {
		return 0, false
	}
	return binary.BigEndian.Uint32(b[at : at+4]), true
}

// walChecksum computes SQLite's cumulative WAL checksum over 8-byte blocks.
func walChecksum(bigEndian bool, data []byte, s0, s1 uint32) (uint32, uint32) {
	n := len(data) - (len(data) % 8)
	for i := 0; i < n; i += 8 {
		var x0, x1 uint32
		if bigEndian {
			x0 = binary.BigEndian.Uint32(data[i : i+4])
			x1 = binary.BigEndian.Uint32(data[i+4 : i+8])
		} else {
			x0 = binary.LittleEndian.Uint32(data[i : i+4])
			x1 = binary.LittleEndian.Uint32(data[i+4 : i+8])
		}
		s0 += x0 + s1
		s1 += x1 + s0
	}
	return s0, s1
}

type walIndex struct {
	pageSize int
	overlay  map[uint32]int
	dbPages  uint32
	hasPages bool
}

type walID struct {
	valid bool
	bytes [12]byte
}

func walIdentity(wal []byte) walID {
	if len(wal) < 24 {
		return walID{}
	}
	var id walID
	id.valid = true
	copy(id.bytes[:], wal[12:24])
	return id
}

func indexWAL(wal []byte) walIndex {
	var out walIndex
	if len(wal) < walHeaderSize {
		return out
	}
	magic, ok := be32(wal, 0)
	if !ok {
		return out
	}
	var bigEndian bool
	switch magic {
	case 0x377f0682:
		bigEndian = false
	case 0x377f0683:
		bigEndian = true
	default:
		return out
	}
	rawPS, ok := be32(wal, 8)
	if !ok {
		return out
	}
	ps := int(rawPS)
	if ps < 512 || ps > 65536 || (ps&(ps-1)) != 0 {
		return out
	}
	h0, h1 := walChecksum(bigEndian, wal[:24], 0, 0)
	wantH0, ok0 := be32(wal, 24)
	wantH1, ok1 := be32(wal, 28)
	if !ok0 || !ok1 || h0 != wantH0 || h1 != wantH1 {
		return out
	}
	salts := wal[16:24]
	out.pageSize = ps
	out.overlay = make(map[uint32]int)
	s0, s1 := h0, h1
	pending := make(map[uint32]int)
	at := walHeaderSize
	for at+walFrameHeaderSize+ps <= len(wal) {
		frame := wal[at : at+walFrameHeaderSize]
		page, _ := be32(frame, 0)
		commit, _ := be32(frame, 4)
		if !bytes.Equal(frame[8:16], salts) || page == 0 {
			break
		}
		data := wal[at+walFrameHeaderSize : at+walFrameHeaderSize+ps]
		s0, s1 = walChecksum(bigEndian, frame[:8], s0, s1)
		s0, s1 = walChecksum(bigEndian, data, s0, s1)
		f0, _ := be32(frame, 16)
		f1, _ := be32(frame, 20)
		if s0 != f0 || s1 != f1 {
			break
		}
		pending[page] = at + walFrameHeaderSize
		if commit > 0 {
			for k, v := range pending {
				out.overlay[k] = v
			}
			clear(pending)
			out.dbPages = commit
			out.hasPages = true
		}
		at += walFrameHeaderSize + ps
	}
	return out
}

// OpenSQLite reads the SQLite database at path and its -wal companion read-only,
// refusing symlinks and FIFOs via safefs.ReadBoundedRegular, without taking locks
// or creating -shm/-wal files. Retries up to 3 times if a concurrent checkpoint or
// rollback journal is active.
func OpenSQLite(path string) (*DB, error) {
	wal := WALPath(path)
	journal := journalPath(path)
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(50*attempt) * time.Millisecond)
		}
		if j := lstatStamp(journal); j.exists && j.size > 0 {
			continue
		}
		walBefore, _, err := readCappedRegular(wal)
		if err != nil {
			return nil, err
		}
		idBefore := walIdentity(walBefore)
		clear(walBefore)

		mainStamp := lstatStamp(path)
		mainBytes, mainExists, err := readCappedRegular(path)
		if err != nil {
			return nil, err
		}
		if !mainExists {
			return nil, &SQLError{Kind: SQLErrMissing}
		}

		walAfter, _, err := readCappedRegular(wal)
		if err != nil {
			clear(mainBytes)
			return nil, err
		}
		idAfter := walIdentity(walAfter)
		if idBefore != idAfter || lstatStamp(path) != mainStamp {
			clear(mainBytes)
			clear(walAfter)
			continue
		}
		return openSQLiteOwned(mainBytes, walAfter)
	}
	return nil, &SQLError{Kind: SQLErrBusy}
}

// OpenSQLiteNoSymlinks is an alias for OpenSQLite (which always refuses symlinks and FIFOs).
func OpenSQLiteNoSymlinks(path string) (*DB, error) {
	return OpenSQLite(path)
}

// OpenSQLiteFromBytes constructs a DB from copies of mainBytes and walBytes.
func OpenSQLiteFromBytes(mainBytes, walBytes []byte) (*DB, error) {
	mainCopy := make([]byte, len(mainBytes))
	copy(mainCopy, mainBytes)
	walCopy := make([]byte, len(walBytes))
	copy(walCopy, walBytes)
	return openSQLiteOwned(mainCopy, walCopy)
}

var (
	sqliteHeaderMagic = []byte("SQLite format 3\x00")
	sqliteUTF8Enc     = []byte{0, 0, 0, 1}
	sqliteZeroEnc     = []byte{0, 0, 0, 0}
)

func openSQLiteOwned(mainBytes, walBytes []byte) (*DB, error) {
	idx := indexWAL(walBytes)
	var pageSize, reserved int
	switch {
	case len(mainBytes) >= 100:
		if !bytes.HasPrefix(mainBytes, sqliteHeaderMagic) {
			clear(mainBytes)
			clear(walBytes)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "no SQLite header"}
		}
		raw, _ := be16(mainBytes, 16)
		if raw == 1 {
			pageSize = 65536
		} else {
			pageSize = int(raw)
		}
		enc := mainBytes[56:60]
		if !bytes.Equal(enc, sqliteUTF8Enc) && !bytes.Equal(enc, sqliteZeroEnc) {
			clear(mainBytes)
			clear(walBytes)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "text isn't UTF-8"}
		}
		reserved = int(mainBytes[20])
	case idx.pageSize > 0:
		pageSize = idx.pageSize
		reserved = 0
	default:
		clear(mainBytes)
		clear(walBytes)
		return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "too short"}
	}

	if pageSize < 512 || pageSize > 65536 || (pageSize&(pageSize-1)) != 0 {
		clear(mainBytes)
		clear(walBytes)
		return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "bad page size"}
	}

	var overlay map[uint32]int
	var walPages uint32
	var hasWalPages bool
	if idx.pageSize == pageSize {
		overlay = idx.overlay
		walPages = idx.dbPages
		hasWalPages = idx.hasPages
	}

	usable := max(pageSize-reserved, 0)
	if usable < 480 {
		clear(mainBytes)
		clear(walBytes)
		return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "bad reserved space"}
	}

	filePagesInt := len(mainBytes) / pageSize
	var filePages uint32
	if filePagesInt > math.MaxUint32 {
		filePages = math.MaxUint32
	} else {
		//nolint:gosec // G115: filePagesInt is non-negative and bounded by MaxUint32 above.
		filePages = uint32(filePagesInt)
	}

	var pages uint32
	switch {
	case hasWalPages:
		pages = walPages
	case len(mainBytes) >= 100:
		c1, ok1 := be32(mainBytes, 24)
		c2, ok2 := be32(mainBytes, 92)
		hp, ok3 := be32(mainBytes, 28)
		if ok1 && ok2 && ok3 && c1 == c2 && hp > 0 {
			pages = hp
		} else {
			pages = filePages
		}
	default:
		pages = filePages
	}

	db := &DB{
		main:     mainBytes,
		wal:      walBytes,
		overlay:  overlay,
		pageSize: pageSize,
		usable:   usable,
		pages:    pages,
	}
	if db.page(1) == nil {
		db.Close()
		return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "no first page"}
	}
	return db, nil
}

func (db *DB) page(n uint32) []byte {
	if db == nil || n == 0 || n > db.pages {
		return nil
	}
	if off, ok := db.overlay[n]; ok {
		if off < 0 || off+db.pageSize > len(db.wal) {
			return nil
		}
		return db.wal[off : off+db.pageSize]
	}
	start := int(n-1) * db.pageSize
	if start < 0 || start+db.pageSize > len(db.main) {
		return nil
	}
	return db.main[start : start+db.pageSize]
}

func (db *DB) walk(root uint32) ([]sqlCell, error) {
	type frame struct {
		page  uint32
		depth int
	}
	var out []sqlCell
	visited := make(map[uint32]struct{})
	stack := []frame{{page: root, depth: 0}}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur.depth > maxBTreeDepth {
			zeroCells(out)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "a b-tree loops"}
		}
		if _, seen := visited[cur.page]; seen {
			zeroCells(out)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "a b-tree loops"}
		}
		visited[cur.page] = struct{}{}

		pg := db.page(cur.page)
		if pg == nil {
			zeroCells(out)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "a page is missing"}
		}
		h := 0
		if cur.page == 1 {
			h = 100
		}
		if h >= len(pg) {
			zeroCells(out)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "short page"}
		}
		kind := pg[h]
		cellCountU16, ok := be16(pg, h+3)
		if !ok {
			zeroCells(out)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "short page"}
		}
		cellCount := int(cellCountU16)

		switch kind {
		case 0x05:
			right, okR := be32(pg, h+8)
			if !okR {
				zeroCells(out)
				return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "short page"}
			}
			children := make([]uint32, 0, cellCount+1)
			for i := range cellCount {
				ptrU16, okP := be16(pg, h+12+2*i)
				if !okP {
					zeroCells(out)
					return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "bad cell"}
				}
				child, okC := be32(pg, int(ptrU16))
				if !okC {
					zeroCells(out)
					return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "bad cell"}
				}
				children = append(children, child)
			}
			children = append(children, right)
			for i := len(children) - 1; i >= 0; i-- {
				stack = append(stack, frame{page: children[i], depth: cur.depth + 1})
			}
		case 0x0D:
			for i := range cellCount {
				ptrU16, okP := be16(pg, h+8+2*i)
				if !okP {
					zeroCells(out)
					return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "bad cell"}
				}
				cell, err := db.leafCell(pg, int(ptrU16), visited)
				if err != nil {
					zeroCells(out)
					return nil, err
				}
				out = append(out, cell)
			}
		default:
			zeroCells(out)
			return nil, &SQLError{Kind: SQLErrCorrupt, Detail: "not a table b-tree page"}
		}
	}
	return out, nil
}

func (db *DB) leafCell(pg []byte, at int, visited map[uint32]struct{}) (sqlCell, error) {
	bad := &SQLError{Kind: SQLErrCorrupt, Detail: "bad cell"}
	totalU64, a, ok := readVarint(pg, at)
	if !ok {
		return sqlCell{}, bad
	}
	rowidU64, b, ok := readVarint(pg, at+a)
	if !ok {
		return sqlCell{}, bad
	}
	//nolint:gosec // G115: MaxSQLiteFile is positive (256 MiB).
	if totalU64 > uint64(MaxSQLiteFile) {
		return sqlCell{}, bad
	}
	//nolint:gosec // G115: totalU64 <= MaxSQLiteFile (256 MiB), fits safely in int.
	total := int(totalU64)
	start := at + a + b
	u := db.usable
	x := u - 35
	var local int
	if total <= x {
		local = total
	} else {
		m := ((u - 12) * 32 / 255) - 23
		k := m + ((total - m) % (u - 4))
		if k <= x {
			local = k
		} else {
			local = m
		}
	}
	if start < 0 || local < 0 || start+local > len(pg) {
		return sqlCell{}, bad
	}
	head := pg[start : start+local]

	// Walk the entire overflow chain before allocating the payload buffer so a
	// corrupt cell claiming a huge payload fails without reserving memory.
	var chain [][]byte
	if local < total {
		next, okN := be32(pg, start+local)
		if !okN {
			return sqlCell{}, bad
		}
		have := local
		for have < total {
			if next == 0 {
				return sqlCell{}, &SQLError{Kind: SQLErrCorrupt, Detail: "an overflow chain breaks or loops"}
			}
			if _, seen := visited[next]; seen {
				return sqlCell{}, &SQLError{Kind: SQLErrCorrupt, Detail: "an overflow chain breaks or loops"}
			}
			visited[next] = struct{}{}
			ov := db.page(next)
			if ov == nil {
				return sqlCell{}, &SQLError{Kind: SQLErrCorrupt, Detail: "an overflow page is missing"}
			}
			take := min(total-have, u-4)
			if take < 0 || 4+take > len(ov) {
				return sqlCell{}, bad
			}
			chain = append(chain, ov[4:4+take])
			have += take
			nextVal, okNext := be32(ov, 0)
			if !okNext {
				return sqlCell{}, bad
			}
			next = nextVal
		}
	}

	payload := make([]byte, 0, total)
	payload = append(payload, head...)
	for _, part := range chain {
		payload = append(payload, part...)
	}
	//nolint:gosec // G115: SQLite rowid is a two's-complement signed 64-bit varint.
	return sqlCell{rowid: int64(rowidU64), payload: payload}, nil
}

// Table looks up table name (case-insensitively) in sqlite_schema.
func (db *DB) Table(name string) (Table, error) {
	cells, err := db.walk(1)
	if err != nil {
		return Table{}, err
	}
	defer zeroCells(cells)

	for _, cell := range cells {
		vals, recErr := parseRecord(cell.payload)
		if recErr != nil {
			return Table{}, recErr
		}
		field := func(idx int) string {
			if idx >= len(vals) {
				return ""
			}
			s, _ := vals[idx].Text()
			return s
		}
		isTable := strings.EqualFold(field(0), "table") && strings.EqualFold(field(1), name)
		if !isTable {
			for i := range vals {
				vals[i].Zero()
			}
			continue
		}
		var rootInt int64
		var hasRoot bool
		if len(vals) > 3 {
			rootInt, hasRoot = vals[3].Int()
		}
		sqlText := field(4)
		for i := range vals {
			vals[i].Zero()
		}
		if !hasRoot || rootInt <= 0 || rootInt > math.MaxUint32 {
			return Table{}, &SQLError{Kind: SQLErrCorrupt, Detail: "a table has no root page"}
		}
		cols, rowidCol, okCols := ParseCreateTableColumns(sqlText)
		if !okCols {
			return Table{}, &SQLError{Kind: SQLErrWithoutRowid, Detail: name}
		}
		return Table{
			Name:        name,
			Root:        uint32(rootInt),
			Columns:     cols,
			RowIDColumn: rowidCol,
		}, nil
	}
	return Table{}, &SQLError{Kind: SQLErrNoTable, Detail: name}
}

// UserVersion returns PRAGMA user_version from the database header.
func (db *DB) UserVersion() int64 {
	pg := db.page(1)
	if pg == nil {
		return 0
	}
	v, ok := be32(pg, 60)
	if !ok {
		return 0
	}
	//nolint:gosec // G115: SQLite user_version is stored as a big-endian signed 32-bit integer.
	return int64(int32(v))
}

// Rows reads every row of table. Callers should call ZeroRows(rows) when done.
func (db *DB) Rows(table Table) ([]Row, error) {
	cells, err := db.walk(table.Root)
	if err != nil {
		return nil, err
	}
	defer zeroCells(cells)

	out := make([]Row, 0, len(cells))
	for _, cell := range cells {
		vals, recErr := parseRecord(cell.payload)
		if recErr != nil {
			ZeroRows(out)
			return nil, recErr
		}
		if len(vals) < len(table.Columns) {
			padded := make([]Value, len(table.Columns))
			copy(padded, vals)
			vals = padded
		}
		if table.RowIDColumn >= 0 && table.RowIDColumn < len(vals) && vals[table.RowIDColumn].Kind == ValueNull {
			vals[table.RowIDColumn] = Value{Kind: ValueInt, IntVal: cell.rowid}
		}
		out = append(out, Row{RowID: cell.rowid, Values: vals})
	}
	return out, nil
}

// ColumnTexts reads ONLY the UTF-8 text column at textCol for rows where
// mustBeEmptyCol (if >= 0) is NULL or zero-length, skipping every other column
// without decoding or copying its bytes.
func (db *DB) ColumnTexts(table Table, textCol int, mustBeEmptyCol int) ([]string, error) {
	cells, err := db.walk(table.Root)
	if err != nil {
		return nil, err
	}
	defer zeroCells(cells)

	var out []string
	for _, cell := range cells {
		text, ok, recErr := recordTextOnly(cell.payload, textCol, mustBeEmptyCol)
		if recErr != nil {
			return nil, recErr
		}
		if ok {
			out = append(out, text)
		}
	}
	return out, nil
}

func recordTextOnly(payload []byte, textCol int, mustBeEmptyCol int) (string, bool, error) {
	bad := &SQLError{Kind: SQLErrCorrupt, Detail: "bad record"}
	headerLenU64, at, ok := readVarint(payload, 0)
	if !ok || headerLenU64 > uint64(len(payload)) {
		return "", false, bad
	}
	//nolint:gosec // G115: headerLenU64 <= len(payload), fits in int.
	headerLen := int(headerLenU64)
	var types []uint64
	for at < headerLen {
		t, n, okT := readVarint(payload, at)
		if !okT {
			return "", false, bad
		}
		types = append(types, t)
		at += n
	}
	body := headerLen
	var found string
	hasFound := false
	for idx, t := range types {
		var colLen int
		switch {
		case t == 0 || t == 8 || t == 9:
			colLen = 0
		case t >= 1 && t <= 4:
			colLen = int(t)
		case t == 5:
			colLen = 6
		case t == 6 || t == 7:
			colLen = 8
		case t == 10 || t == 11:
			return "", false, bad
		default:
			u := (t - 12) / 2
			rem := len(payload) - body
			//nolint:gosec // G115: body <= len(payload) so rem >= 0.
			if rem < 0 || u > uint64(rem) {
				return "", false, bad
			}
			//nolint:gosec // G115: u <= len(payload)-body, fits in int.
			colLen = int(u)
		}
		if body+colLen > len(payload) {
			return "", false, bad
		}
		if mustBeEmptyCol >= 0 && idx == mustBeEmptyCol && colLen > 0 {
			return "", false, nil
		}
		if idx == textCol && t >= 12 && colLen > 0 {
			slice := payload[body : body+colLen]
			if utf8.Valid(slice) {
				found = string(slice)
				hasFound = true
			}
		}
		body += colLen
	}
	return found, hasFound, nil
}

// readVarint reads a SQLite big-endian 1-to-9 byte varint at offset at.
func readVarint(b []byte, at int) (uint64, int, bool) {
	var v uint64
	for i := range 9 {
		if at+i < 0 || at+i >= len(b) {
			return 0, 0, false
		}
		x := b[at+i]
		if i == 8 {
			return (v << 8) | uint64(x), 9, true
		}
		v = (v << 7) | uint64(x&0x7f)
		if x&0x80 == 0 {
			return v, i + 1, true
		}
	}
	return 0, 0, false
}

func parseRecord(payload []byte) ([]Value, error) {
	bad := &SQLError{Kind: SQLErrCorrupt, Detail: "bad record"}
	headerLenU64, at, ok := readVarint(payload, 0)
	if !ok || headerLenU64 > uint64(len(payload)) {
		return nil, bad
	}
	//nolint:gosec // G115: headerLenU64 <= len(payload), fits in int.
	headerLen := int(headerLenU64)
	var types []uint64
	for at < headerLen {
		t, n, okT := readVarint(payload, at)
		if !okT {
			return nil, bad
		}
		types = append(types, t)
		at += n
	}

	readSignedInt := func(n int, body int) (int64, bool) {
		if n <= 0 || body+n > len(payload) {
			return 0, false
		}
		b := payload[body : body+n]
		var v int64
		if b[0]&0x80 != 0 {
			v = -1
		}
		for _, x := range b {
			v = (v << 8) | int64(x)
		}
		return v, true
	}

	body := headerLen
	out := make([]Value, 0, len(types))
	cleanup := func() {
		for i := range out {
			out[i].Zero()
		}
	}

	for _, t := range types {
		var val Value
		var n int
		switch {
		case t == 0:
			val = Value{Kind: ValueNull}
		case t >= 1 && t <= 4:
			n = int(t)
			iv, okI := readSignedInt(n, body)
			if !okI {
				cleanup()
				return nil, bad
			}
			val = Value{Kind: ValueInt, IntVal: iv}
		case t == 5:
			n = 6
			iv, okI := readSignedInt(6, body)
			if !okI {
				cleanup()
				return nil, bad
			}
			val = Value{Kind: ValueInt, IntVal: iv}
		case t == 6:
			n = 8
			iv, okI := readSignedInt(8, body)
			if !okI {
				cleanup()
				return nil, bad
			}
			val = Value{Kind: ValueInt, IntVal: iv}
		case t == 7:
			n = 8
			if body+8 > len(payload) {
				cleanup()
				return nil, bad
			}
			bits := binary.BigEndian.Uint64(payload[body : body+8])
			val = Value{Kind: ValueReal, RealVal: math.Float64frombits(bits)}
		case t == 8:
			val = Value{Kind: ValueInt, IntVal: 0}
		case t == 9:
			val = Value{Kind: ValueInt, IntVal: 1}
		case t == 10 || t == 11:
			cleanup()
			return nil, bad
		default:
			u := (t - 12) / 2
			rem := len(payload) - body
			//nolint:gosec // G115: body <= len(payload) so rem >= 0.
			if rem < 0 || u > uint64(rem) {
				cleanup()
				return nil, bad
			}
			//nolint:gosec // G115: u <= len(payload)-body, fits in int.
			n = int(u)
			held := make([]byte, n)
			copy(held, payload[body:body+n])
			if t%2 == 0 {
				val = Value{Kind: ValueBlob, data: held}
			} else {
				val = Value{Kind: ValueText, data: held}
			}
		}
		body += n
		out = append(out, val)
	}
	return out, nil
}

func splitTop(s string) []string {
	var out []string
	depth := 0
	var quote rune
	start := 0
	for i, c := range s {
		if quote != 0 {
			closes := (quote == '[' && c == ']') || (quote != '[' && c == quote)
			if closes {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`', '[':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func unquoteIdent(name string) string {
	n := strings.TrimSpace(name)
	if len(n) >= 2 {
		first, last := n[0], n[len(n)-1]
		if (first == '"' && last == '"') ||
			(first == '`' && last == '`') ||
			(first == '\'' && last == '\'') ||
			(first == '[' && last == ']') {
			n = n[1 : len(n)-1]
		}
	}
	return strings.ToLower(n)
}

func firstWord(def string) (string, string) {
	d := strings.TrimLeftFunc(def, unicode.IsSpace)
	if d == "" {
		return "", ""
	}
	var closeByte byte
	switch d[0] {
	case '"':
		closeByte = '"'
	case '`':
		closeByte = '`'
	case '[':
		closeByte = ']'
	case '\'':
		closeByte = '\''
	}
	end := len(d)
	if closeByte != 0 {
		if idx := strings.IndexByte(d[1:], closeByte); idx >= 0 {
			end = idx + 2
		}
	} else {
		if idx := strings.IndexFunc(d, unicode.IsSpace); idx >= 0 {
			end = idx
		}
	}
	return d[:end], d[end:]
}

func collapseSpacesUpper(s string) string {
	return strings.ToUpper(strings.Join(strings.Fields(s), " "))
}

func isSQLIdentByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') ||
		(b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '$' || b >= 0x80
}

func hasConstraintPrefix(upper, pfx string) bool {
	if !strings.HasPrefix(upper, pfx) {
		return false
	}
	if len(upper) == len(pfx) {
		return true
	}
	return !isSQLIdentByte(upper[len(pfx)])
}

// ParseCreateTableColumns extracts lowercase column names and the INTEGER PRIMARY KEY
// column index (-1 if none) from a CREATE TABLE statement. Returns (_, -1, false) for
// WITHOUT ROWID tables or malformed statements lacking parentheses.
func ParseCreateTableColumns(sql string) ([]string, int, bool) {
	openIdx := strings.IndexByte(sql, '(')
	closeIdx := strings.LastIndexByte(sql, ')')
	if openIdx < 0 || closeIdx < 0 {
		return nil, -1, false
	}
	if closeIdx <= openIdx {
		return nil, -1, true
	}
	tail := collapseSpacesUpper(sql[closeIdx+1:])
	if strings.Contains(tail, "WITHOUT ROWID") {
		return nil, -1, false
	}
	constraintPrefixes := [...]string{
		"CONSTRAINT",
		"PRIMARY KEY",
		"UNIQUE",
		"CHECK",
		"FOREIGN KEY",
	}
	var cols []string
	rowidCol := -1
	for _, rawDef := range splitTop(sql[openIdx+1 : closeIdx]) {
		def := strings.TrimSpace(rawDef)
		if def == "" {
			continue
		}
		upper := collapseSpacesUpper(def)
		isQuotedStart := def[0] == '"' || def[0] == '`' || def[0] == '[' || def[0] == '\''
		isConstraint := false
		if !isQuotedStart {
			for _, pfx := range constraintPrefixes {
				if hasConstraintPrefix(upper, pfx) {
					isConstraint = true
					break
				}
			}
		}
		if isConstraint {
			continue
		}
		name, rest := firstWord(def)
		restUpper := collapseSpacesUpper(rest)
		if strings.HasPrefix(restUpper, "INTEGER PRIMARY KEY") && !strings.Contains(restUpper, " DESC") {
			rowidCol = len(cols)
		}
		cols = append(cols, unquoteIdent(name))
	}
	return cols, rowidCol, true
}
