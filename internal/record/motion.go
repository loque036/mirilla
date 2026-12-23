package record

import (
	"math"

	"github.com/loque036/mirilla/internal/store"
)

// Frames are this wide when they are searched for movement. Small enough to be
// quick, large enough for a person at the end of a garden.
const frameWidth = 160

const (
	warmUp  = 15 // frames before anything counts as movement
	lagging = 3  // frames between the two pictures that are compared
)

// detector finds movement in small grey pictures, about five per second. A
// pixel moves when it differs both from the usual picture and from the picture
// a moment ago: a parked car stops counting as soon as it stands still.
type detector struct {
	w, h  int
	usual []float32
	noise []float32 // how much each pixel changes anyway: leaves, a clock
	past  [lagging][]byte
	moved []bool
	seen  int
	hot   int

	cell   []int                                    // which cell of a mask each pixel is in
	masked [store.MaskColumns * store.MaskRows]bool // movement here doesn't count
	where  [store.MaskColumns * store.MaskRows]bool // cells with movement, counted or not
}

func newDetector(w, h int) *detector {
	d := &detector{w: w, h: h, usual: make([]float32, w*h), noise: make([]float32, w*h), moved: make([]bool, w*h), cell: make([]int, w*h)}
	for i := range d.cell {
		d.cell[i] = i/w*store.MaskRows/h*store.MaskColumns + i%w*store.MaskColumns/w
	}
	return d
}

// mask leaves out parts of the picture. How much has to move in the rest stays
// the same: covering a tree must not make the camera jumpy everywhere else.
func (d *detector) mask(m store.Mask) {
	for i := range d.masked {
		d.masked[i] = m.Covers(i)
	}
}

// limits turns a sensitivity from 1 to 10 into the share of the picture that
// has to move, and how much brighter or darker a pixel has to get.
func limits(sensitivity int) (share float64, step float32) {
	s := float64(min(max(sensitivity, 1), 10))
	return 0.05 * math.Pow(0.01, (s-1)/9), float32(30 - 2*s)
}

func (d *detector) reset(f []byte) {
	for i, v := range f {
		d.usual[i], d.noise[i] = float32(v), 1
	}
	for i := range d.past {
		d.past[i] = append(d.past[i][:0], f...)
	}
	d.hot = 0
}

// frame looks at the next picture. A level of 1 or more is enough movement for
// this sensitivity; moving is true once that lasts for two pictures.
func (d *detector) frame(f []byte, sensitivity int) (level float64, moving bool) {
	if d.seen == 0 {
		d.reset(f)
	}
	share, step := limits(sensitivity)
	before := d.past[d.seen%lagging]
	// A cloud, or the camera adjusting itself, changes the whole picture alike.
	shift := median(len(f), func(i int) int { return int(f[i]) - int(d.usual[i]) })
	shiftBefore := median(len(f), func(i int) int { return int(f[i]) - int(before[i]) })

	clear(d.where[:])
	changed := 0
	for i, v := range f {
		diff := abs(float32(v) - d.usual[i] - shift)
		limit := min(max(step, 3*d.noise[i]), 60)
		away := diff > limit
		if away {
			changed++
		}
		d.moved[i] = away && abs(float32(v)-float32(before[i])-shiftBefore) > step*0.6
		rate := float32(0.05)
		if away {
			rate = 0.02
		}
		d.usual[i] += (float32(v) - d.usual[i]) * rate
		d.noise[i] += (min(diff, 30) - d.noise[i]) * 0.005
	}
	copy(before, f)
	d.seen++

	// Lights going on or off, or night vision switching.
	if changed > len(f)*7/10 {
		d.reset(f)
		return 0, false
	}
	level = float64(d.clusters()) / float64(len(f)) / share
	if d.seen <= warmUp {
		return level, false
	}
	if level >= 1 {
		d.hot++
	} else {
		d.hot = 0
	}
	return level, d.hot >= 2
}

// clusters counts moving pixels that have moving neighbours. Lonely ones are
// noise, and those under the mask are only noted.
func (d *detector) clusters() int {
	n := 0
	for y := 1; y < d.h-1; y++ {
		for x := 1; x < d.w-1; x++ {
			i := y*d.w + x
			if !d.moved[i] {
				continue
			}
			near := 0
			for _, row := range [3]int{i - d.w, i, i + d.w} {
				for _, on := range d.moved[row-1 : row+2] {
					if on {
						near++
					}
				}
			}
			if near < 4 {
				continue
			}
			c := d.cell[i]
			d.where[c] = true
			if !d.masked[c] {
				n++
			}
		}
	}
	return n
}

func abs(v float32) float32 { return max(v, -v) }

// median of n values between -255 and 255.
func median(n int, value func(int) int) float32 {
	var seen [511]int
	for i := range n {
		seen[value(i)+255]++
	}
	sum := 0
	for v, c := range seen {
		if sum += c; sum*2 >= n {
			return float32(v - 255)
		}
	}
	return 0
}
