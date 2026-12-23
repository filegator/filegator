package qr

import (
	"strings"
	"testing"
)

func TestSpecsAreConsistent(t *testing.T) {
	for v := 1; v <= 10; v++ {
		s := specs[v]
		g2 := s.blocks - s.group1
		if s.group1 < 0 || g2 < 0 {
			t.Errorf("v%d: group counts invalid", v)
		}
		data := s.group1*s.group1Data + g2*s.group2Data
		if data+s.blocks*s.ecPer != s.total {
			t.Errorf("v%d: data %d + ec %d*%d != total %d", v, data, s.blocks, s.ecPer, s.total)
		}
	}
}

func TestVersionInfoMatchesKnownValue(t *testing.T) {
	// ISO/IEC 18004: version 7 information bits are 0x07C94.
	got := 7<<12 | bchRemainder(7<<12, 0x1F25)
	if got != 0x07C94 {
		t.Errorf("version 7 info = 0x%05X, want 0x07C94", got)
	}
}

func TestFormatInfoMask(t *testing.T) {
	c, err := Encode("hello")
	if err != nil {
		t.Fatal(err)
	}
	// Read one full format copy back and check the EC level is M (bits 13-14
	// of the 15-bit field, or 00 after undoing the XOR mask).
	var format int
	for i := 0; i <= 5; i++ {
		if c.Modules[i][8] {
			format |= 1 << uint(i)
		}
	}
	if c.Modules[7][8] {
		format |= 1 << 6
	}
	if c.Modules[8][8] {
		format |= 1 << 7
	}
	if c.Modules[8][7] {
		format |= 1 << 8
	}
	for i := 9; i < 15; i++ {
		if c.Modules[8][14-i] {
			format |= 1 << uint(i)
		}
	}
	format ^= 0x5412
	if (format>>13)&0x3 != 0 {
		t.Errorf("format EC bits = %d, want 0 (M)", (format>>13)&0x3)
	}
}

func TestEncodeRoundTripCodewords(t *testing.T) {
	text := "otpauth://totp/FileGator:alice?secret=JBSWY3DPEHPK3PXP&issuer=FileGator&algorithm=SHA1&digits=6&period=30"
	c, err := Encode(text)
	if err != nil {
		t.Fatal(err)
	}
	if c.Version < 1 || c.Version > 10 {
		t.Fatalf("unexpected version %d", c.Version)
	}
	// Recover the format bits, determine mask, unmask the data area, read the
	// bit stream back in the same zigzag order, and check it carries the text.
	var format int
	for i := 0; i <= 5; i++ {
		if c.Modules[i][8] {
			format |= 1 << uint(i)
		}
	}
	if c.Modules[7][8] {
		format |= 1 << 6
	}
	if c.Modules[8][8] {
		format |= 1 << 7
	}
	if c.Modules[8][7] {
		format |= 1 << 8
	}
	for i := 9; i < 15; i++ {
		if c.Modules[8][14-i] {
			format |= 1 << uint(i)
		}
	}
	format ^= 0x5412
	if bchRemainder(format, 0x537) != 0 {
		t.Errorf("format bits 0x%X have a non-zero BCH remainder", format)
	}
	mask := (format >> 10) & 0x7
	if mask > 7 {
		t.Fatalf("invalid mask %d", mask)
	}

	// Function module map for reading data back.
	size := c.Size
	fn := make([][]bool, size)
	for y := range fn {
		fn[y] = make([]bool, size)
	}
	mark := func(x, y int) {
		if x >= 0 && y >= 0 && x < size && y < size {
			fn[y][x] = true
		}
	}
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			mark(3+dx, 3+dy)
			mark(size-4+dx, 3+dy)
			mark(3+dx, size-4+dy)
		}
	}
	for i := 8; i < size-8; i++ {
		mark(i, 6)
		mark(6, i)
	}
	for _, cy := range alignment[c.Version] {
		for _, cx := range alignment[c.Version] {
			if (cx == 6 && cy == 6) || (cx == 6 && cy == size-7) || (cx == size-7 && cy == 6) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					mark(cx+dx, cy+dy)
				}
			}
		}
	}
	for i := 0; i <= 8; i++ {
		mark(8, i)
		mark(i, 8)
	}
	for i := 0; i < 8; i++ {
		mark(size-1-i, 8)
		mark(8, size-1-i)
	}
	if c.Version >= 7 {
		for i := 0; i < 18; i++ {
			a := size - 11 + i%3
			b := i / 3
			mark(a, b)
			mark(b, a)
		}
	}

	var bits []bool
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
				if fn[y][x] {
					continue
				}
				v := c.Modules[y][x]
				if maskBit(mask, x, y) {
					v = !v
				}
				bits = append(bits, v)
			}
		}
	}
	readByte := func(pos int) byte {
		var b byte
		for i := 0; i < 8; i++ {
			if bits[pos+i] {
				b |= 1 << uint(7-i)
			}
		}
		return b
	}

	// The matrix holds interleaved blocks; reconstruct the original data
	// codewords the same way the encoder split them.
	s := specs[c.Version]
	g2 := s.blocks - s.group1
	dataLen := s.group1*s.group1Data + g2*s.group2Data
	if len(bits) < dataLen*8 {
		t.Fatalf("not enough data bits: %d", len(bits))
	}
	interleaved := make([]byte, 0, s.total)
	for i := 0; i < s.total; i++ {
		interleaved = append(interleaved, readByte(i*8))
	}
	blocks := make([][]byte, s.blocks)
	for i := range blocks {
		n := s.group1Data
		if i >= s.group1 {
			n = s.group2Data
		}
		blocks[i] = make([]byte, n)
	}
	pos := 0
	maxData := s.group1Data
	if s.group2Data > maxData {
		maxData = s.group2Data
	}
	for i := 0; i < maxData; i++ {
		for b := range blocks {
			if i < len(blocks[b]) {
				blocks[b][i] = interleaved[pos]
				pos++
			}
		}
	}
	var data []bool
	for _, block := range blocks {
		for _, v := range block {
			for i := 7; i >= 0; i-- {
				data = append(data, (v>>uint(i))&1 == 1)
			}
		}
	}
	bits = data

	mode := 0
	for i := 0; i < 4; i++ {
		if bits[i] {
			mode |= 1 << uint(3-i)
		}
	}
	if mode != 4 {
		t.Fatalf("mode indicator = %d, want 4 (byte)", mode)
	}
	countBits := 8
	if c.Version >= 10 {
		countBits = 16
	}
	count := 0
	for i := 0; i < countBits; i++ {
		if bits[4+i] {
			count |= 1 << uint(countBits-1-i)
		}
	}
	if count != len(text) {
		t.Fatalf("character count = %d, want %d", count, len(text))
	}
	var got strings.Builder
	for i := 0; i < count; i++ {
		got.WriteByte(readByte(4 + countBits + i*8))
	}
	if got.String() != text {
		t.Errorf("decoded %q, want %q", got.String(), text)
	}
}

func TestEncodeTooLong(t *testing.T) {
	if _, err := Encode(strings.Repeat("x", 300)); err != ErrTooLong {
		t.Fatalf("err = %v, want ErrTooLong", err)
	}
}

func TestSVGIsSelfContained(t *testing.T) {
	c, err := Encode("https://example.test/totp")
	if err != nil {
		t.Fatal(err)
	}
	svg := c.SVG(200)
	for _, want := range []string{
		"<svg ", "</svg>", `viewBox="0 0 `, `width="200"`, `role="img"`,
		`aria-label="QR code"`, `<path d="M`, `fill="#000"`, `fill="#fff"`,
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("SVG missing %q", want)
		}
	}
	if strings.Contains(svg, "<script") || strings.Contains(svg, "href=") {
		t.Error("SVG must not load external content")
	}
}
