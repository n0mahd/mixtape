package webauth

import (
	"fmt"
	"math"
	"net/url"
	"strings"
)

// ECLevel selects QR code error correction level (ISO/IEC 18004).
type ECLevel int

const (
	// ECLevelL recovers up to ~7% codeword errors.
	ECLevelL ECLevel = iota
	// ECLevelM recovers up to ~15% codeword errors (Mixtape default).
	ECLevelM
)

const (
	qrQuietZone      = 4
	qrMaxVersion     = 10
	qrMaxPayloadSize = 513 // ISO/IEC 18004 V10-M numeric upper bound
)

// QRCode holds a rendered ISO/IEC 18004 QR code module matrix.
type QRCode struct {
	Version int
	Level   ECLevel
	Size    int
	modules []bool // row-major Size*Size; true = dark
}

// At reports whether module (x, y) is dark.
func (q *QRCode) At(x, y int) bool {
	if q == nil || x < 0 || y < 0 || x >= q.Size || y >= q.Size {
		return false
	}
	return q.modules[y*q.Size+x]
}

// PairURI builds the mixtape://pair?hub=...&code=... deep-link payload for
// iPhone pairing QR codes, matching crates/mixtape-web/src/qr.rs.
func PairURI(origin, code string) string {
	return "mixtape://pair?hub=" + url.QueryEscape(origin) + "&code=" + url.QueryEscape(code)
}

// QRSVG encodes payload into a single-path QR code SVG at Error Correction
// Level M (versions 1–10) with a 4-module white quiet zone. Returns ("", false)
// if payload does not fit within version 10 Level M.
func QRSVG(payload string) (string, bool) {
	return QRSVGWithLevel(payload, ECLevelM)
}

// QRSVGWithLevel encodes payload into a single-path QR code SVG at level
// (ECLevelM or ECLevelL, versions 1–10) with a 4-module white quiet zone.
func QRSVGWithLevel(payload string, level ECLevel) (string, bool) {
	code, ok := EncodeQR([]byte(payload), level)
	if !ok {
		return "", false
	}
	return code.SVG(), true
}

// SVG renders q as a single-path crispEdges inline SVG with a 4-module white
// quiet zone, matching crates/mixtape-web/src/qr.rs byte-for-byte in structure.
func (q *QRCode) SVG() string {
	total := q.Size + qrQuietZone*2
	var out strings.Builder
	out.Grow(q.Size * q.Size * 4)
	fmt.Fprintf(
		&out,
		`<svg class="pair-qr" viewBox="0 0 %d %d" role="img" aria-label="QR code to pair an iPhone" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#111" d="`,
		total, total, total, total,
	)
	for y := range q.Size {
		x := 0
		for x < q.Size {
			if q.At(x, y) {
				start := x
				for x < q.Size && q.At(x, y) {
					x++
				}
				run := x - start
				fmt.Fprintf(&out, "M%d %dh%dv1h-%dz", start+qrQuietZone, y+qrQuietZone, run, run)
			} else {
				x++
			}
		}
	}
	out.WriteString(`"/></svg>`)
	return out.String()
}

type qrMode int

const (
	qrModeNumeric qrMode = iota
	qrModeAlphanumeric
	qrModeByte
)

type qrVersionSpec struct {
	totalCW  int
	ecPerBlk int
	g1Blocks int
	g1DataCW int
	g2Blocks int
	g2DataCW int
}

func (s qrVersionSpec) dataCW() int {
	return s.g1Blocks*s.g1DataCW + s.g2Blocks*s.g2DataCW
}

// ISO/IEC 18004 Table 9 for versions 1..10 (index 1..10).
var qrSpecsL = [qrMaxVersion + 1]qrVersionSpec{
	1:  {totalCW: 26, ecPerBlk: 7, g1Blocks: 1, g1DataCW: 19},
	2:  {totalCW: 44, ecPerBlk: 10, g1Blocks: 1, g1DataCW: 34},
	3:  {totalCW: 70, ecPerBlk: 15, g1Blocks: 1, g1DataCW: 55},
	4:  {totalCW: 100, ecPerBlk: 20, g1Blocks: 1, g1DataCW: 80},
	5:  {totalCW: 134, ecPerBlk: 26, g1Blocks: 1, g1DataCW: 108},
	6:  {totalCW: 172, ecPerBlk: 18, g1Blocks: 2, g1DataCW: 68},
	7:  {totalCW: 196, ecPerBlk: 20, g1Blocks: 2, g1DataCW: 78},
	8:  {totalCW: 242, ecPerBlk: 24, g1Blocks: 2, g1DataCW: 97},
	9:  {totalCW: 292, ecPerBlk: 30, g1Blocks: 2, g1DataCW: 116},
	10: {totalCW: 346, ecPerBlk: 18, g1Blocks: 2, g1DataCW: 68, g2Blocks: 2, g2DataCW: 69},
}

var qrSpecsM = [qrMaxVersion + 1]qrVersionSpec{
	1:  {totalCW: 26, ecPerBlk: 10, g1Blocks: 1, g1DataCW: 16},
	2:  {totalCW: 44, ecPerBlk: 16, g1Blocks: 1, g1DataCW: 28},
	3:  {totalCW: 70, ecPerBlk: 26, g1Blocks: 1, g1DataCW: 44},
	4:  {totalCW: 100, ecPerBlk: 18, g1Blocks: 2, g1DataCW: 32},
	5:  {totalCW: 134, ecPerBlk: 24, g1Blocks: 2, g1DataCW: 43},
	6:  {totalCW: 172, ecPerBlk: 16, g1Blocks: 4, g1DataCW: 27},
	7:  {totalCW: 196, ecPerBlk: 18, g1Blocks: 4, g1DataCW: 31},
	8:  {totalCW: 242, ecPerBlk: 22, g1Blocks: 2, g1DataCW: 38, g2Blocks: 2, g2DataCW: 39},
	9:  {totalCW: 292, ecPerBlk: 22, g1Blocks: 3, g1DataCW: 36, g2Blocks: 2, g2DataCW: 37},
	10: {totalCW: 346, ecPerBlk: 26, g1Blocks: 4, g1DataCW: 43, g2Blocks: 1, g2DataCW: 44},
}

// ISO/IEC 18004 Annex E alignment pattern center coordinates for versions 1..10.
var qrAlignCoords = [qrMaxVersion + 1][]int{
	2:  {6, 18},
	3:  {6, 22},
	4:  {6, 26},
	5:  {6, 30},
	6:  {6, 34},
	7:  {6, 22, 38},
	8:  {6, 24, 42},
	9:  {6, 26, 46},
	10: {6, 28, 50},
}

const qrAlphanumericTable = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:"

// EncodeQR encodes data into an ISO/IEC 18004 QR code (versions 1–10) at level
// (ECLevelM or ECLevelL). Returns (nil, false) if data exceeds version 10 capacity.
func EncodeQR(data []byte, level ECLevel) (*QRCode, bool) {
	if level != ECLevelL && level != ECLevelM {
		return nil, false
	}
	if len(data) > qrMaxPayloadSize && level == ECLevelM {
		return nil, false
	}
	if len(data) > 652 { // ISO/IEC 18004 V10-L numeric upper bound
		return nil, false
	}

	mode := pickQRMode(data)
	version := 0
	var spec qrVersionSpec
	for v := 1; v <= qrMaxVersion; v++ {
		s := qrSpecFor(v, level)
		if qrEncodedBitLen(mode, v, len(data)) <= s.dataCW()*8 {
			version = v
			spec = s
			break
		}
	}
	if version == 0 {
		return nil, false
	}

	dataCW := buildQRDataCodewords(mode, version, data, spec.dataCW())
	finalCW := interleaveQRBlocks(dataCW, spec)

	size := 4*version + 17
	base := make([]bool, size*size)
	isFunc := make([]bool, size*size)

	drawQRFunctionPatterns(base, isFunc, version, size)
	drawQRCodewords(base, isFunc, size, finalCW)

	bestMask := 0
	bestPenalty := math.MaxInt
	var bestModules []bool
	for mask := range 8 {
		cand := make([]bool, len(base))
		copy(cand, base)
		applyQRMask(cand, isFunc, size, mask)
		drawQRFormatBits(cand, size, level, mask)
		p := qrPenaltyScore(cand, size)
		if p < bestPenalty {
			bestPenalty = p
			bestMask = mask
			bestModules = cand
		}
	}
	_ = bestMask

	return &QRCode{
		Version: version,
		Level:   level,
		Size:    size,
		modules: bestModules,
	}, true
}

func qrSpecFor(version int, level ECLevel) qrVersionSpec {
	if level == ECLevelL {
		return qrSpecsL[version]
	}
	return qrSpecsM[version]
}

func pickQRMode(data []byte) qrMode {
	if len(data) == 0 {
		return qrModeByte
	}
	allNum := true
	allAlnum := true
	for _, b := range data {
		if b < '0' || b > '9' {
			allNum = false
		}
		if strings.IndexByte(qrAlphanumericTable, b) < 0 {
			allAlnum = false
		}
	}
	if allNum {
		return qrModeNumeric
	}
	if allAlnum {
		return qrModeAlphanumeric
	}
	return qrModeByte
}

func qrCharCountBits(mode qrMode, version int) int {
	if version <= 9 {
		switch mode {
		case qrModeNumeric:
			return 10
		case qrModeAlphanumeric:
			return 9
		case qrModeByte:
			return 8
		}
		return 8
	}
	switch mode {
	case qrModeNumeric:
		return 12
	case qrModeAlphanumeric:
		return 11
	case qrModeByte:
		return 16
	}
	return 16
}

func qrEncodedBitLen(mode qrMode, version, n int) int {
	bits := 4 + qrCharCountBits(mode, version)
	switch mode {
	case qrModeNumeric:
		bits += (n / 3) * 10
		switch n % 3 {
		case 1:
			bits += 4
		case 2:
			bits += 7
		}
	case qrModeAlphanumeric:
		bits += (n / 2) * 11
		if n%2 == 1 {
			bits += 6
		}
	case qrModeByte:
		bits += n * 8
	}
	return bits
}

type bitBuffer struct {
	bits []uint8
}

func (b *bitBuffer) appendBits(val uint32, count int) {
	for i := count - 1; i >= 0; i-- {
		b.bits = append(b.bits, uint8((val>>uint(i))&1))
	}
}

func buildQRDataCodewords(mode qrMode, version int, data []byte, capCW int) []byte {
	var bb bitBuffer
	switch mode {
	case qrModeNumeric:
		bb.appendBits(0b0001, 4)
		bb.appendBits(uint32(len(data)), qrCharCountBits(mode, version)) // #nosec G115 -- len(data) <= 652
		for i := 0; i < len(data); i += 3 {
			rem := min(3, len(data)-i)
			v := uint32(0)
			for j := range rem {
				v = v*10 + uint32(data[i+j]-'0')
			}
			switch rem {
			case 3:
				bb.appendBits(v, 10)
			case 2:
				bb.appendBits(v, 7)
			default:
				bb.appendBits(v, 4)
			}
		}
	case qrModeAlphanumeric:
		bb.appendBits(0b0010, 4)
		bb.appendBits(uint32(len(data)), qrCharCountBits(mode, version)) // #nosec G115 -- len(data) <= 652
		for i := 0; i < len(data); i += 2 {
			v1 := uint32(strings.IndexByte(qrAlphanumericTable, data[i])) // #nosec G115 -- validated in pickQRMode
			if i+1 < len(data) {
				v2 := uint32(strings.IndexByte(qrAlphanumericTable, data[i+1])) // #nosec G115 -- validated in pickQRMode
				bb.appendBits(v1*45+v2, 11)
			} else {
				bb.appendBits(v1, 6)
			}
		}
	case qrModeByte:
		bb.appendBits(0b0100, 4)
		bb.appendBits(uint32(len(data)), qrCharCountBits(mode, version)) // #nosec G115 -- len(data) <= 652
		for _, c := range data {
			bb.appendBits(uint32(c), 8)
		}
	}

	capBits := capCW * 8
	term := min(4, capBits-len(bb.bits))
	bb.appendBits(0, term)
	if pad := (8 - (len(bb.bits) % 8)) % 8; pad > 0 {
		bb.appendBits(0, pad)
	}
	padBytes := [2]uint32{0xEC, 0x11}
	for idx := 0; len(bb.bits) < capBits; idx++ {
		bb.appendBits(padBytes[idx&1], 8)
	}

	out := make([]byte, capCW)
	for i := range capCW {
		var b byte
		for bit := range 8 {
			b = (b << 1) | bb.bits[i*8+bit]
		}
		out[i] = b
	}
	return out
}

// Reed-Solomon over GF(256) with primitive polynomial x^8+x^4+x^3+x^2+1 (0x11D).

func gfMul(a, b byte) byte {
	var p byte
	for range 8 {
		if b&1 != 0 {
			p ^= a
		}
		hi := a & 0x80
		a <<= 1
		if hi != 0 {
			a ^= 0x1D
		}
		b >>= 1
	}
	return p
}

func rsGeneratorPoly(degree int) []byte {
	gen := make([]byte, degree)
	gen[degree-1] = 1
	root := byte(1)
	for range degree {
		for j := range degree {
			gen[j] = gfMul(gen[j], root)
			if j+1 < degree {
				gen[j] ^= gen[j+1]
			}
		}
		root = gfMul(root, 0x02)
	}
	return gen
}

func rsRemainder(data, gen []byte) []byte {
	rem := make([]byte, len(gen))
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[len(rem)-1] = 0
		for i, g := range gen {
			rem[i] ^= gfMul(g, factor)
		}
	}
	return rem
}

func interleaveQRBlocks(dataCW []byte, spec qrVersionSpec) []byte {
	totalBlocks := spec.g1Blocks + spec.g2Blocks
	dataBlocks := make([][]byte, 0, totalBlocks)
	ecBlocks := make([][]byte, 0, totalBlocks)
	gen := rsGeneratorPoly(spec.ecPerBlk)

	offset := 0
	for range spec.g1Blocks {
		blk := dataCW[offset : offset+spec.g1DataCW]
		offset += spec.g1DataCW
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsRemainder(blk, gen))
	}
	for range spec.g2Blocks {
		blk := dataCW[offset : offset+spec.g2DataCW]
		offset += spec.g2DataCW
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsRemainder(blk, gen))
	}

	maxDataLen := spec.g1DataCW
	if spec.g2Blocks > 0 && spec.g2DataCW > maxDataLen {
		maxDataLen = spec.g2DataCW
	}

	out := make([]byte, 0, spec.totalCW)
	for i := range maxDataLen {
		for _, blk := range dataBlocks {
			if i < len(blk) {
				out = append(out, blk[i])
			}
		}
	}
	for i := range spec.ecPerBlk {
		for _, ec := range ecBlocks {
			out = append(out, ec[i])
		}
	}
	return out
}

func drawQRFunctionPatterns(mod, isFunc []bool, version, size int) {
	setFn := func(x, y int, dark bool) {
		if x >= 0 && y >= 0 && x < size && y < size {
			mod[y*size+x] = dark
			isFunc[y*size+x] = true
		}
	}

	// Timing patterns.
	for i := range size {
		setFn(6, i, i%2 == 0)
		setFn(i, 6, i%2 == 0)
	}

	// 3 Finder patterns (7x7) + 1-module light separators.
	finders := [3][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}}
	for _, f := range finders {
		cx, cy := f[0], f[1]
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				dist := max(absInt(dx), absInt(dy))
				dark := dist != 2 && dist != 4
				setFn(cx+dx, cy+dy, dark)
			}
		}
	}

	// Alignment patterns (5x5).
	coords := qrAlignCoords[version]
	for i, cy := range coords {
		for j, cx := range coords {
			if (i == 0 && j == 0) || (i == 0 && j == len(coords)-1) || (i == len(coords)-1 && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					dist := max(absInt(dx), absInt(dy))
					setFn(cx+dx, cy+dy, dist != 1)
				}
			}
		}
	}

	// Reserve format info strips + dark module (actual format bits written after masking).
	for i := range 9 {
		setFn(8, i, false)
		setFn(i, 8, false)
	}
	for i := range 8 {
		setFn(size-1-i, 8, false)
		setFn(8, size-1-i, false)
	}
	setFn(8, size-8, true)

	// Version info blocks for versions >= 7 (BCH(18, 6)).
	if version >= 7 {
		rem := version
		for range 12 {
			rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
		}
		bits := (version << 12) | rem
		for i := range 18 {
			dark := (bits>>uint(i))&1 != 0
			a := size - 11 + i%3
			b := i / 3
			setFn(a, b, dark)
			setFn(b, a, dark)
		}
	}
}

func drawQRCodewords(mod, isFunc []bool, size int, codewords []byte) {
	bitIdx := 0
	totalBits := len(codewords) * 8
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		upward := ((right + 1) & 2) == 0
		for vert := range size {
			y := vert
			if upward {
				y = size - 1 - vert
			}
			for j := range 2 {
				x := right - j
				if isFunc[y*size+x] {
					continue
				}
				dark := false
				if bitIdx < totalBits {
					dark = (codewords[bitIdx>>3]>>uint(7-(bitIdx&7)))&1 != 0
				}
				mod[y*size+x] = dark
				bitIdx++
			}
		}
	}
}

func applyQRMask(mod, isFunc []bool, size, mask int) {
	for y := range size {
		for x := range size {
			if isFunc[y*size+x] {
				continue
			}
			var invert bool
			switch mask {
			case 0:
				invert = (x+y)%2 == 0
			case 1:
				invert = y%2 == 0
			case 2:
				invert = x%3 == 0
			case 3:
				invert = (x+y)%3 == 0
			case 4:
				invert = (x/3+y/2)%2 == 0
			case 5:
				invert = (x*y)%2+(x*y)%3 == 0
			case 6:
				invert = ((x*y)%2+(x*y)%3)%2 == 0
			case 7:
				invert = ((x+y)%2+(x*y)%3)%2 == 0
			}
			if invert {
				mod[y*size+x] = !mod[y*size+x]
			}
		}
	}
}

func drawQRFormatBits(mod []bool, size int, level ECLevel, mask int) {
	ecBits := 0 // ECLevelM = 00
	if level == ECLevelL {
		ecBits = 1 // ECLevelL = 01
	}
	data := (ecBits << 3) | mask
	rem := data
	for range 10 {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := ((data << 10) | rem) ^ 0x5412

	bitAt := func(i int) bool { return (bits>>uint(i))&1 != 0 }

	// First copy (top-left).
	for i := range 6 {
		mod[i*size+8] = bitAt(i)
	}
	mod[7*size+8] = bitAt(6)
	mod[8*size+8] = bitAt(7)
	mod[8*size+7] = bitAt(8)
	for i := 9; i < 15; i++ {
		mod[8*size+(14-i)] = bitAt(i)
	}

	// Second copy (top-right and bottom-left).
	for i := range 8 {
		mod[8*size+(size-1-i)] = bitAt(i)
	}
	for i := 8; i < 15; i++ {
		mod[(size-15+i)*size+8] = bitAt(i)
	}
	mod[(size-8)*size+8] = true
}

func qrPenaltyScore(mod []bool, size int) int {
	penalty := 0

	// N1: adjacent same-color modules in rows and columns (5+ in a row).
	for y := range size {
		runColor := mod[y*size]
		runLen := 1
		for x := 1; x < size; x++ {
			if mod[y*size+x] == runColor {
				runLen++
			} else {
				if runLen >= 5 {
					penalty += 3 + (runLen - 5)
				}
				runColor = mod[y*size+x]
				runLen = 1
			}
		}
		if runLen >= 5 {
			penalty += 3 + (runLen - 5)
		}
	}
	for x := range size {
		runColor := mod[x]
		runLen := 1
		for y := 1; y < size; y++ {
			if mod[y*size+x] == runColor {
				runLen++
			} else {
				if runLen >= 5 {
					penalty += 3 + (runLen - 5)
				}
				runColor = mod[y*size+x]
				runLen = 1
			}
		}
		if runLen >= 5 {
			penalty += 3 + (runLen - 5)
		}
	}

	// N2: 2x2 blocks of same color.
	for y := range size - 1 {
		for x := range size - 1 {
			c := mod[y*size+x]
			if c == mod[y*size+x+1] && c == mod[(y+1)*size+x] && c == mod[(y+1)*size+x+1] {
				penalty += 3
			}
		}
	}

	// N3: finder-like patterns 1:1:3:1:1 with 4 light modules on either side.
	for y := range size {
		for x := range size - 10 {
			if matchesFinderPatternRow(mod, y*size+x, 1) {
				penalty += 40
			}
		}
	}
	for x := range size {
		for y := range size - 10 {
			if matchesFinderPatternRow(mod, y*size+x, size) {
				penalty += 40
			}
		}
	}

	// N4: dark/light balance.
	dark := 0
	for _, m := range mod {
		if m {
			dark++
		}
	}
	total := size * size
	k := absInt(dark*20-total*10) / total
	penalty += k * 10
	return penalty
}

func matchesFinderPatternRow(mod []bool, start, step int) bool {
	// 10111010000 or 00001011101
	a := mod[start] && !mod[start+step] && mod[start+2*step] && mod[start+3*step] && mod[start+4*step] &&
		!mod[start+5*step] && mod[start+6*step] && !mod[start+7*step] && !mod[start+8*step] && !mod[start+9*step] && !mod[start+10*step]
	if a {
		return true
	}
	return !mod[start] && !mod[start+step] && !mod[start+2*step] && !mod[start+3*step] && mod[start+4*step] &&
		!mod[start+5*step] && mod[start+6*step] && mod[start+7*step] && mod[start+8*step] && !mod[start+9*step] && mod[start+10*step]
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
