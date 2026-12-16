// Package qr implements a pure-Go ISO/IEC 18004 QR Code encoder (Byte mode, EC Level L,
// Versions 1..20, up to 858 bytes) that renders self-contained vector SVGs with zero dependencies.
package qr

import (
	"bytes"
	"errors"
	"fmt"
	"math"
)

// MaxBytes is the maximum payload size (Version 20-L, Byte mode) supported by RenderSVG.
const MaxBytes = 858

// ErrTooLong is returned when input exceeds MaxBytes.
var ErrTooLong = errors.New("data exceeds QR capacity")

type verInfo struct {
	ver        int
	ecPerBlock int
	g1Blocks   int
	g1Data     int
	g2Blocks   int
	align      []int
}

var versionsL = []verInfo{
	{}, // 0 unused
	{1, 7, 1, 19, 0, nil},
	{2, 10, 1, 34, 0, []int{6, 18}},
	{3, 15, 1, 55, 0, []int{6, 22}},
	{4, 20, 1, 80, 0, []int{6, 26}},
	{5, 26, 1, 108, 0, []int{6, 30}},
	{6, 18, 2, 68, 0, []int{6, 34}},
	{7, 20, 2, 78, 0, []int{6, 22, 38}},
	{8, 24, 2, 97, 0, []int{6, 24, 42}},
	{9, 30, 2, 116, 0, []int{6, 26, 46}},
	{10, 18, 2, 68, 2, []int{6, 28, 50}},
	{11, 20, 4, 81, 0, []int{6, 30, 54}},
	{12, 24, 2, 92, 2, []int{6, 32, 58}},
	{13, 26, 4, 107, 0, []int{6, 34, 62}},
	{14, 30, 3, 115, 1, []int{6, 26, 46, 66}},
	{15, 22, 5, 87, 1, []int{6, 26, 48, 70}},
	{16, 24, 5, 98, 1, []int{6, 26, 50, 74}},
	{17, 28, 1, 107, 5, []int{6, 30, 54, 78}},
	{18, 30, 5, 120, 1, []int{6, 30, 56, 82}},
	{19, 28, 3, 113, 4, []int{6, 30, 58, 86}},
	{20, 28, 3, 107, 5, []int{6, 34, 62, 90}},
}

func (v verInfo) totalData() int {
	return v.g1Blocks*v.g1Data + v.g2Blocks*(v.g1Data+1)
}

func (v verInfo) countBits() int {
	if v.ver <= 9 {
		return 8
	}
	return 16
}

func (v verInfo) maxBytes() int {
	overheadBits := 4 + v.countBits()
	return (v.totalData()*8 - overheadBits) / 8
}

// encodeMatrix encodes payload into an N x N boolean grid (true = dark module).
func encodeMatrix(data []byte) ([][]bool, error) {
	var vi verInfo
	for i := 1; i < len(versionsL); i++ {
		if len(data) <= versionsL[i].maxBytes() {
			vi = versionsL[i]
			break
		}
	}
	if vi.ver == 0 {
		return nil, ErrTooLong
	}

	codewords := buildCodewords(data, vi)
	size := 17 + 4*vi.ver
	base := make([][]bool, size)
	isFunc := make([][]bool, size)
	for y := range base {
		base[y] = make([]bool, size)
		isFunc[y] = make([]bool, size)
	}

	drawFunctionPatterns(base, isFunc, vi)
	drawCodewords(base, isFunc, codewords)

	bestPenalty := math.MaxInt
	var bestGrid [][]bool
	for mask := 0; mask < 8; mask++ {
		cand := make([][]bool, size)
		for y := 0; y < size; y++ {
			cand[y] = make([]bool, size)
			copy(cand[y], base[y])
			for x := 0; x < size; x++ {
				if !isFunc[y][x] && maskBit(mask, x, y) {
					cand[y][x] = !cand[y][x]
				}
			}
		}
		drawFormatBits(cand, mask)
		if p := penalty(cand); p < bestPenalty {
			bestPenalty = p
			bestGrid = cand
		}
	}
	return bestGrid, nil
}

// RenderSVG generates a compact, crisp SVG QR code with a 4-module quiet zone.
func RenderSVG(data []byte) ([]byte, error) {
	grid, err := encodeMatrix(data)
	if err != nil {
		return nil, err
	}
	n := len(grid)
	const quiet = 4
	dim := n + quiet*2
	var b bytes.Buffer
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="QR Code">`, dim, dim)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#ffffff"/>`, dim, dim)
	b.WriteString(`<path fill="#090a0d" d="`)
	for y := 0; y < n; y++ {
		x := 0
		for x < n {
			if !grid[y][x] {
				x++
				continue
			}
			run := 1
			for x+run < n && grid[y][x+run] {
				run++
			}
			fmt.Fprintf(&b, "M%d,%dh%dv1h-%dz", x+quiet, y+quiet, run, run)
			x += run
		}
	}
	b.WriteString(`"/></svg>`)
	return b.Bytes(), nil
}

type bitBuf struct {
	bits []uint8
}

func (b *bitBuf) appendBits(val uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		b.bits = append(b.bits, uint8((val>>i)&1))
	}
}

func buildCodewords(data []byte, vi verInfo) []byte {
	totalData := vi.totalData()
	capBits := totalData * 8
	var bb bitBuf
	bb.appendBits(0b0100, 4) // Byte mode
	bb.appendBits(uint32(len(data)), vi.countBits())
	for _, c := range data {
		bb.appendBits(uint32(c), 8)
	}
	term := min(4, capBits-len(bb.bits))
	if term > 0 {
		bb.appendBits(0, term)
	}
	for len(bb.bits)%8 != 0 {
		bb.appendBits(0, 1)
	}
	raw := make([]byte, len(bb.bits)/8, totalData)
	for i := range raw {
		var v byte
		for j := 0; j < 8; j++ {
			v = (v << 1) | bb.bits[i*8+j]
		}
		raw[i] = v
	}
	pads := [2]byte{0xEC, 0x11}
	for i := 0; len(raw) < totalData; i++ {
		raw = append(raw, pads[i&1])
	}

	numBlocks := vi.g1Blocks + vi.g2Blocks
	dataBlocks := make([][]byte, numBlocks)
	ecBlocks := make([][]byte, numBlocks)
	gen := rsGeneratorPoly(vi.ecPerBlock)
	off := 0
	for i := 0; i < numBlocks; i++ {
		dlen := vi.g1Data
		if i >= vi.g1Blocks {
			dlen++
		}
		blk := raw[off : off+dlen]
		off += dlen
		dataBlocks[i] = blk
		ecBlocks[i] = rsRemainder(blk, gen)
	}

	maxDataLen := vi.g1Data
	if vi.g2Blocks > 0 {
		maxDataLen++
	}
	out := make([]byte, 0, totalData+numBlocks*vi.ecPerBlock)
	for col := 0; col < maxDataLen; col++ {
		for b := 0; b < numBlocks; b++ {
			if col < len(dataBlocks[b]) {
				out = append(out, dataBlocks[b][col])
			}
		}
	}
	for col := 0; col < vi.ecPerBlock; col++ {
		for b := 0; b < numBlocks; b++ {
			out = append(out, ecBlocks[b][col])
		}
	}
	return out
}

func gfMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x1D)
		z ^= ((y >> i) & 1) * x
	}
	return z
}

func rsGeneratorPoly(degree int) []byte {
	res := make([]byte, degree)
	res[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := 0; j < degree; j++ {
			res[j] = gfMul(res[j], root)
			if j+1 < degree {
				res[j] ^= res[j+1]
			}
		}
		root = gfMul(root, 0x02)
	}
	return res
}

func rsRemainder(data, gen []byte) []byte {
	rem := make([]byte, len(gen))
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[len(rem)-1] = 0
		for j, g := range gen {
			rem[j] ^= gfMul(g, factor)
		}
	}
	return rem
}

func setFunc(grid, isFunc [][]bool, x, y int, dark bool) {
	n := len(grid)
	if x >= 0 && x < n && y >= 0 && y < n {
		grid[y][x] = dark
		isFunc[y][x] = true
	}
}

func drawFinder(grid, isFunc [][]bool, cx, cy int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			dist := max(absInt(dx), absInt(dy))
			setFunc(grid, isFunc, cx+dx, cy+dy, dist != 2 && dist != 4)
		}
	}
}

func drawAlignment(grid, isFunc [][]bool, cx, cy int) {
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			setFunc(grid, isFunc, cx+dx, cy+dy, max(absInt(dx), absInt(dy)) != 1)
		}
	}
}

func drawFunctionPatterns(grid, isFunc [][]bool, vi verInfo) {
	n := len(grid)
	for i := 0; i < n; i++ {
		setFunc(grid, isFunc, 6, i, i%2 == 0)
		setFunc(grid, isFunc, i, 6, i%2 == 0)
	}
	drawFinder(grid, isFunc, 3, 3)
	drawFinder(grid, isFunc, n-4, 3)
	drawFinder(grid, isFunc, 3, n-4)

	k := len(vi.align)
	for i := 0; i < k; i++ {
		for j := 0; j < k; j++ {
			if (i == 0 && j == 0) || (i == 0 && j == k-1) || (i == k-1 && j == 0) {
				continue
			}
			drawAlignment(grid, isFunc, vi.align[j], vi.align[i])
		}
	}

	for i := 0; i <= 8; i++ {
		if i != 6 {
			setFunc(grid, isFunc, 8, i, false)
			setFunc(grid, isFunc, i, 8, false)
		}
	}
	for i := 0; i < 8; i++ {
		setFunc(grid, isFunc, n-1-i, 8, false)
		setFunc(grid, isFunc, 8, n-1-i, false)
	}
	setFunc(grid, isFunc, 8, n-8, true)

	if vi.ver >= 7 {
		rem := vi.ver
		for i := 0; i < 12; i++ {
			rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
		}
		bits := (vi.ver << 12) | rem
		for i := 0; i < 18; i++ {
			dark := ((bits >> i) & 1) != 0
			a := n - 11 + i%3
			b := i / 3
			setFunc(grid, isFunc, a, b, dark)
			setFunc(grid, isFunc, b, a, dark)
		}
	}
}

func drawFormatBits(grid [][]bool, mask int) {
	data := (0b01 << 3) | mask // EC Level L = 01
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := ((data << 10) | rem) ^ 0x5412
	n := len(grid)

	for i := 0; i <= 5; i++ {
		grid[i][8] = ((bits >> i) & 1) != 0
	}
	grid[7][8] = ((bits >> 6) & 1) != 0
	grid[8][8] = ((bits >> 7) & 1) != 0
	grid[8][7] = ((bits >> 8) & 1) != 0
	for i := 9; i < 15; i++ {
		grid[8][14-i] = ((bits >> i) & 1) != 0
	}

	for i := 0; i < 8; i++ {
		grid[8][n-1-i] = ((bits >> i) & 1) != 0
	}
	for i := 8; i < 15; i++ {
		grid[n-15+i][8] = ((bits >> i) & 1) != 0
	}
	grid[n-8][8] = true
}

func drawCodewords(grid, isFunc [][]bool, data []byte) {
	n := len(grid)
	bitIdx := 0
	totalBits := len(data) * 8
	upward := true
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < n; vert++ {
			y := vert
			if upward {
				y = n - 1 - vert
			}
			for j := 0; j < 2; j++ {
				x := right - j
				if !isFunc[y][x] {
					dark := false
					if bitIdx < totalBits {
						dark = ((data[bitIdx>>3] >> (7 - (bitIdx & 7))) & 1) != 0
						bitIdx++
					}
					grid[y][x] = dark
				}
			}
		}
		upward = !upward
	}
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
		return (x*y)%2+(x*y)%3 == 0
	case 6:
		return ((x*y)%2+(x*y)%3)%2 == 0
	case 7:
		return ((x+y)%2+(x*y)%3)%2 == 0
	}
	return false
}

func penalty(grid [][]bool) int {
	n := len(grid)
	score := 0

	scoreLine := func(get func(i int) bool) {
		runColor := get(0)
		runLen := 1
		for i := 1; i < n; i++ {
			c := get(i)
			if c == runColor {
				runLen++
				if runLen == 5 {
					score += 3
				} else if runLen > 5 {
					score++
				}
			} else {
				runColor = c
				runLen = 1
			}
		}
		for i := 0; i <= n-7; i++ {
			if get(i) && !get(i+1) && get(i+2) && get(i+3) && get(i+4) && !get(i+5) && get(i+6) {
				leftLight := i >= 4 && !get(i-1) && !get(i-2) && !get(i-3) && !get(i-4)
				rightLight := i+10 < n && !get(i+7) && !get(i+8) && !get(i+9) && !get(i+10)
				if leftLight || rightLight {
					score += 40
				}
			}
		}
	}
	for y := 0; y < n; y++ {
		row := grid[y]
		scoreLine(func(x int) bool { return row[x] })
	}
	for x := 0; x < n; x++ {
		col := x
		scoreLine(func(y int) bool { return grid[y][col] })
	}

	dark := 0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if grid[y][x] {
				dark++
			}
			if y+1 < n && x+1 < n {
				c := grid[y][x]
				if grid[y][x+1] == c && grid[y+1][x] == c && grid[y+1][x+1] == c {
					score += 3
				}
			}
		}
	}

	total := n * n
	k := (absInt(dark*20-total*10) + total - 1) / total
	if k > 0 {
		score += (k - 1) * 10
	}
	return score
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
