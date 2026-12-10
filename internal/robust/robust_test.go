package robust

import (
	"math"
	"testing"
)

func TestOrient(t *testing.T) {
	a, b := [2]float64{0, 0}, [2]float64{2, 0}
	for _, tc := range []struct {
		c    [2]float64
		want int
	}{
		{[2]float64{1, 1}, 1},
		{[2]float64{1, -1}, -1},
		{[2]float64{1, 0}, 0},
		{[2]float64{5, 0}, 0},
	} {
		if got := Orient(a, b, tc.c); got != tc.want {
			t.Fatalf("Orient(%v, %v, %v) = %d, want %d", a, b, tc.c, got, tc.want)
		}
	}
}

// Three points on the line y = x whose float64 determinant is not zero, and
// the same with the third point moved by the smallest step float64 has.
func TestOrientIsExact(t *testing.T) {
	a := [2]float64{0.1, 0.1}
	b := [2]float64{0.3, 0.3}
	c := [2]float64{0.7, 0.7}
	if got := Orient(a, b, c); got != 0 {
		t.Fatalf("on the line: %d", got)
	}
	if got := Orient(a, b, [2]float64{0.7, math.Nextafter(0.7, 1)}); got != 1 {
		t.Fatalf("one step above the line: %d", got)
	}
	if got := Orient(a, b, [2]float64{0.7, math.Nextafter(0.7, 0)}); got != -1 {
		t.Fatalf("one step below the line: %d", got)
	}
	// Swapping two points flips the sign, cycling them keeps it.
	up := [2]float64{0.7, math.Nextafter(0.7, 1)}
	if Orient(b, a, up) != -1 || Orient(b, up, a) != 1 || Orient(up, a, b) != 1 {
		t.Fatal("the sign does not follow the order of the points")
	}
}

func TestOnSegment(t *testing.T) {
	a, b := [2]float64{0.1, 0.1}, [2]float64{0.7, 0.7}
	if !OnSegment(a, b, [2]float64{0.3, 0.3}) || !OnSegment(a, b, a) || !OnSegment(a, b, b) {
		t.Fatal("points of the segment reported off it")
	}
	if OnSegment(a, b, [2]float64{0.9, 0.9}) {
		t.Fatal("a point past the end reported on the segment")
	}
	if OnSegment(a, b, [2]float64{0.3, math.Nextafter(0.3, 1)}) {
		t.Fatal("a point off the line reported on the segment")
	}
}
