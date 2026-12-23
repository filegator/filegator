// Package qr encodes short text as a QR Code and renders it as SVG.
//
// It exists so the TOTP enrolment screen can show a scannable QR code without
// adding a dependency for it. Only byte mode at error-correction level M and
// versions 1 to 10 are implemented — enough for an otpauth:// URI, which is
// well under 213 bytes — and the output is plain SVG that needs no script or
// image request.
package qr

import (
	"errors"
	"fmt"
	"strings"
)

// ErrTooLong is returned when the text does not fit versions 1 to 10.
var ErrTooLong = errors.New("qr: text is too long")

// blockSpec lists the data and error-correction codewords per block at level
// M for each supported version. group1 counts blocks of group1Data; the rest
// are group2 blocks of group2Data. The QR spec's larger-data blocks come
// second, and all of them are one codeword longer than the first group.
type blockSpec struct {
	total      int // total codewords, including error correction
	ecPer      int // error-correction codewords per block
	blocks     int
	group1     int // number of blocks in group 1
	group1Data int
	group2Data int
}

// Level M totals and capacities for versions 1..10, from ISO/IEC 18004.
var specs = [11]blockSpec{
	{}, // version 0 unused
	{total: 26, ecPer: 10, blocks: 1, group1: 1, group1Data: 16},
	{total: 44, ecPer: 16, blocks: 1, group1: 1, group1Data: 28},
	{total: 70, ecPer: 26, blocks: 1, group1: 1, group1Data: 44},
	{total: 100, ecPer: 18, blocks: 2, group1: 2, group1Data: 32},
	{total: 134, ecPer: 24, blocks: 2, group1: 2, group1Data: 43},
	{total: 172, ecPer: 16, blocks: 4, group1: 4, group1Data: 27},
	{total: 196, ecPer: 18, blocks: 4, group1: 4, group1Data: 31},
	{total: 242, ecPer: 22, blocks: 4, group1: 2, group2Data: 39, group1Data: 38},
	{total: 292, ecPer: 22, blocks: 5, group1: 3, group1Data: 36, group2Data: 37},
	{total: 346, ecPer: 26, blocks: 5, group1: 4, group1Data: 43, group2Data: 44},
}

// alignment lists the pattern centre coordinates for each version.
var alignment = [11][]int{
	nil,
	nil,
	{6, 18},
	{6, 22},
	{6, 26},
	{6, 30},
	{6, 34},
	{6, 22, 38},
	{6, 24, 42},
	{6, 26, 46},
	{6, 28, 50},
}

// Code is a rendered QR matrix.
type Code struct {
	Version int
	Size    int
	// Modules[y][x] is true for a dark module.
	Modules [][]bool
}

// Encode builds the QR matrix for text.
func Encode(text string) (*Code, error) {
	data := []byte(text)
	version := 0
	for v := 1; v <= 10; v++ {
		if fits(v, len(data)) {
			version = v
			break
		}
	}
	if version == 0 {
		return nil, ErrTooLong
	}
	bits := encodeData(version, data)
	codewords := addErrorCorrection(version, bits)
	return buildMatrix(version, codewords), nil
}

func countBits(version int) int {
	if version <= 9 {
		return 8
	}
	return 16
}

func dataCodewords(version int) int {
	s := specs[version]
	g2 := s.blocks - s.group1
	return s.group1*s.group1Data + g2*s.group2Data
}

func fits(version, n int) bool {
	// Mode indicator (4 bits), character count, then 8 bits per byte.
	return 4+countBits(version)+8*n <= dataCodewords(version)*8
}

// bitWriter accumulates the data bit stream.
type bitWriter struct {
	bits []bool
}

func (w *bitWriter) write(value, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bits = append(w.bits, (value>>uint(i))&1 == 1)
	}
}

func encodeData(version int, data []byte) []byte {
	var w bitWriter
	w.write(0b0100, 4) // byte mode
	w.write(len(data), countBits(version))
	for _, b := range data {
		w.write(int(b), 8)
	}
	capacity := dataCodewords(version) * 8
	// Terminator: up to four zero bits.
	term := 4
	if capacity-len(w.bits) < term {
		term = capacity - len(w.bits)
	}
	w.write(0, term)
	// Pad to a byte boundary, then alternate the two pad codewords.
	for len(w.bits)%8 != 0 {
		w.bits = append(w.bits, false)
	}
	pad := [2]byte{0xEC, 0x11}
	for i := 0; len(w.bits) < capacity; i++ {
		w.write(int(pad[i%2]), 8)
	}
	out := make([]byte, capacity/8)
	for i := range out {
		var b byte
		for j := 0; j < 8; j++ {
			if w.bits[i*8+j] {
				b |= 1 << uint(7-j)
			}
		}
		out[i] = b
	}
	return out
}

// GF(256) arithmetic with the QR primitive polynomial 0x11D.
var gfExp [512]byte
var gfLog [256]int

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = i
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[gfLog[a]+gfLog[b]]
}

// rsGenerator returns the generator polynomial of degree n, highest term
// first without its leading 1.
func rsGenerator(n int) []byte {
	poly := []byte{1}
	for i := 0; i < n; i++ {
		next := make([]byte, len(poly)+1)
		root := gfExp[i]
		for j, c := range poly {
			next[j] ^= c
			next[j+1] ^= gfMul(c, root)
		}
		poly = next
	}
	return poly[1:]
}

// rsRemainder computes the error-correction codewords for data.
func rsRemainder(data []byte, ecLen int) []byte {
	gen := rsGenerator(ecLen)
	rem := make([]byte, ecLen)
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[ecLen-1] = 0
		for i, g := range gen {
			rem[i] ^= gfMul(g, factor)
		}
	}
	return rem
}

func addErrorCorrection(version int, data []byte) []byte {
	s := specs[version]
	blocks := make([][]byte, s.blocks)
	ecBlocks := make([][]byte, s.blocks)
	offset := 0
	maxData := s.group1Data
	for i := 0; i < s.blocks; i++ {
		n := s.group1Data
		if i >= s.group1 {
			n = s.group2Data
			if n > maxData {
				maxData = n
			}
		}
		block := data[offset : offset+n]
		offset += n
		blocks[i] = block
		ecBlocks[i] = rsRemainder(block, s.ecPer)
	}
	// Interleave data codewords (shorter blocks skip the last column), then
	// error-correction codewords.
	out := make([]byte, 0, s.total)
	for i := 0; i < maxData; i++ {
		for _, block := range blocks {
			if i < len(block) {
				out = append(out, block[i])
			}
		}
	}
	for i := 0; i < s.ecPer; i++ {
		for _, ec := range ecBlocks {
			out = append(out, ec[i])
		}
	}
	if len(out) != s.total {
		panic(fmt.Sprintf("qr: version %d produced %d codewords, want %d", version, len(out), s.total))
	}
	return out
}

// builder holds the matrix plus a mask of function modules, which are not
// masked or written with data.
type builder struct {
	size int
	mod  [][]bool
	fn   [][]bool
}

func newBuilder(size int) *builder {
	b := &builder{size: size, mod: make([][]bool, size), fn: make([][]bool, size)}
	for y := range b.mod {
		b.mod[y] = make([]bool, size)
		b.fn[y] = make([]bool, size)
	}
	return b
}

func (b *builder) set(x, y int, dark bool) {
	if x < 0 || y < 0 || x >= b.size || y >= b.size {
		return
	}
	b.mod[y][x] = dark
	b.fn[y][x] = true
}

func (b *builder) finder(cx, cy int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			d := max(abs(dx), abs(dy))
			// 7x7 finder with a white separator ring at distance 4.
			b.set(cx+dx, cy+dy, d != 2 && d != 4)
		}
	}
}

func buildMatrix(version int, codewords []byte) *Code {
	size := 17 + 4*version
	b := newBuilder(size)

	// Finders and separators.
	b.finder(3, 3)
	b.finder(size-4, 3)
	b.finder(3, size-4)

	// Timing patterns.
	for i := 8; i < size-8; i++ {
		dark := i%2 == 0
		b.set(i, 6, dark)
		b.set(6, i, dark)
	}

	// Alignment patterns.
	pos := alignment[version]
	for _, cy := range pos {
		for _, cx := range pos {
			if (cx == 6 && cy == 6) || (cx == 6 && cy == size-7) || (cx == size-7 && cy == 6) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					d := max(abs(dx), abs(dy))
					b.set(cx+dx, cy+dy, d != 1)
				}
			}
		}
	}

	// Reserve the format information areas before data placement. The
	// positions are filled with the real bits once the mask is chosen.
	for i := 0; i <= 8; i++ {
		if i != 6 {
			b.set(8, i, false)
			b.set(i, 8, false)
		}
	}
	for i := 0; i < 8; i++ {
		b.set(size-1-i, 8, false)
		b.set(8, size-1-i, false)
	}
	b.set(8, size-8, true) // fixed dark module

	// Version information for versions 7 and up.
	if version >= 7 {
		bits := version<<12 | bchRemainder(version<<12, 0x1F25)
		for i := 0; i < 18; i++ {
			dark := (bits>>uint(i))&1 == 1
			a := size - 11 + i%3
			bb := i / 3
			b.set(a, bb, dark)
			b.set(bb, a, dark)
		}
	}

	// Data modules in the zigzag order, skipping function modules.
	allBits := make([]bool, 0, len(codewords)*8+7)
	for _, c := range codewords {
		for i := 7; i >= 0; i-- {
			allBits = append(allBits, (c>>uint(i))&1 == 1)
		}
	}
	bit := 0
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := ((right + 1) & 2) == 0
				y := vert
				if upward {
					y = size - 1 - vert
				}
				if b.fn[y][x] {
					continue
				}
				dark := false
				if bit < len(allBits) {
					dark = allBits[bit]
				}
				bit++
				b.mod[y][x] = dark
			}
		}
	}

	// Try every mask and keep the one with the lowest penalty.
	bestMask := 0
	var best [][]bool
	bestPenalty := -1
	for mask := 0; mask < 8; mask++ {
		candidate := b.masked(mask)
		penalty := penalty(candidate)
		if bestPenalty < 0 || penalty < bestPenalty {
			bestPenalty = penalty
			bestMask = mask
			best = candidate
		}
	}
	// Format information: level M is 00, mask is three bits. The 10-bit BCH
	// remainder is XORed with the spec's 0x5412 mask.
	format := (0<<3 | bestMask) << 10
	format = (format | bchRemainder(format, 0x537)) ^ 0x5412
	code := &Code{Version: version, Size: size, Modules: best}
	placeFormat(code, format)
	return code
}

func (b *builder) masked(mask int) [][]bool {
	out := make([][]bool, b.size)
	for y := range out {
		out[y] = make([]bool, b.size)
		for x := range out[y] {
			v := b.mod[y][x]
			if !b.fn[y][x] && maskBit(mask, x, y) {
				v = !v
			}
			out[y][x] = v
		}
	}
	return out
}

func maskBit(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (y/2+x/3)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	case 7:
		return ((x+y)%2+x*y%3)%2 == 0
	}
	return false
}

// bchRemainder returns the remainder of value divided by poly over GF(2),
// with poly including its leading term.
func bchRemainder(value, poly int) int {
	deg := 0
	for p := poly; p > 1; p >>= 1 {
		deg++
	}
	for i := 31 - leadingZeros(value); i >= deg; i-- {
		if (value>>uint(i))&1 == 1 {
			value ^= poly << uint(i-deg)
		}
	}
	return value
}

func leadingZeros(v int) int {
	n := 0
	for i := 30; i >= 0; i-- {
		if (v>>uint(i))&1 == 1 {
			return 30 - i
		}
		n++
	}
	return n
}

func placeFormat(c *Code, format int) {
	size := c.Size
	bit := func(i int) bool { return (format>>uint(i))&1 == 1 }
	for i := 0; i <= 5; i++ {
		c.Modules[i][8] = bit(i)
	}
	c.Modules[7][8] = bit(6)
	c.Modules[8][8] = bit(7)
	c.Modules[8][7] = bit(8)
	for i := 9; i < 15; i++ {
		c.Modules[8][14-i] = bit(i)
	}
	for i := 0; i < 8; i++ {
		c.Modules[8][size-1-i] = bit(i)
	}
	for i := 8; i < 15; i++ {
		c.Modules[size-15+i][8] = bit(i)
	}
	c.Modules[size-8][8] = true
}

func penalty(m [][]bool) int {
	n := len(m)
	total := 0
	// Rule 1: rows and columns of five or more equal modules.
	for y := 0; y < n; y++ {
		total += runPenalty(m[y])
	}
	col := make([]bool, n)
	for x := 0; x < n; x++ {
		for y := 0; y < n; y++ {
			col[y] = m[y][x]
		}
		total += runPenalty(col)
	}
	// Rule 2: 2x2 blocks of one colour.
	for y := 0; y < n-1; y++ {
		for x := 0; x < n-1; x++ {
			c := m[y][x]
			if m[y][x+1] == c && m[y+1][x] == c && m[y+1][x+1] == c {
				total += 3
			}
		}
	}
	// Rule 3: the finder-like pattern 1011101 with four lighter modules on
	// either side.
	pattern := []bool{true, false, true, true, true, false, true, false, false, false, false}
	for y := 0; y < n; y++ {
		for x := 0; x+len(pattern) <= n; x++ {
			if matches(m[y][x:x+len(pattern)], pattern) || matches(m[y][x:x+len(pattern)], reversed(pattern)) {
				total += 40
			}
		}
	}
	for x := 0; x < n; x++ {
		for y := 0; y+len(pattern) <= n; y++ {
			line := make([]bool, len(pattern))
			for i := range line {
				line[i] = m[y+i][x]
			}
			if matches(line, pattern) || matches(line, reversed(pattern)) {
				total += 40
			}
		}
	}
	// Rule 4: deviation from 50% dark modules.
	dark := 0
	for _, row := range m {
		for _, v := range row {
			if v {
				dark++
			}
		}
	}
	percent := dark * 100 / (n * n)
	dev := percent - 50
	if dev < 0 {
		dev = -dev
	}
	total += (dev / 5) * 10
	return total
}

func runPenalty(line []bool) int {
	score := 0
	run := 1
	for i := 1; i < len(line); i++ {
		if line[i] == line[i-1] {
			run++
		} else {
			if run >= 5 {
				score += 3 + run - 5
			}
			run = 1
		}
	}
	if run >= 5 {
		score += 3 + run - 5
	}
	return score
}

func matches(have, want []bool) bool {
	for i := range want {
		if have[i] != want[i] {
			return false
		}
	}
	return true
}

func reversed(in []bool) []bool {
	out := make([]bool, len(in))
	for i := range in {
		out[i] = in[len(in)-1-i]
	}
	return out
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// SVG renders the code as a self-contained SVG string with a four-module
// quiet zone. Dark modules are one path so a large code stays small.
func (c *Code) SVG(pixelSize int) string {
	const quiet = 4
	n := c.Size + 2*quiet
	var path strings.Builder
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Modules[y][x] {
				fmt.Fprintf(&path, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	if pixelSize <= 0 {
		pixelSize = 220
	}
	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="QR code" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path d="%s" fill="#000"/></svg>`,
		n, n, pixelSize, pixelSize, n, n, path.String(),
	)
}
