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

// A product of two differences can be too small or too large for float64.
// A product that underflows to zero must not be read as "on the line".
func TestOrientOutsideTheFloatRange(t *testing.T) {
	const tiny = 5e-324
	for _, tc := range []struct {
		name    string
		a, b, c [2]float64
		want    int
	}{
		// The line falls from 3.5,0.5 to 4,0; the point is the smallest
		// float64 above its end.
		{"above the end of an edge", [2]float64{3.5, 0.5}, [2]float64{4, 0}, [2]float64{4, tiny}, 1},
		{"below the end of an edge", [2]float64{3.5, 0.5}, [2]float64{4, 0}, [2]float64{4, -tiny}, -1},
		{"both products underflow", [2]float64{0, 0}, [2]float64{1e-200, 2e-200}, [2]float64{2e-200, 5e-200}, 1},
		{"both products underflow, on the line", [2]float64{0, 0}, [2]float64{1e-200, 1e-200}, [2]float64{3e-200, 3e-200}, 0},
		{"both products overflow", [2]float64{0, 0}, [2]float64{1e200, 1e200}, [2]float64{2e200, 3e200}, 1},
		{"both products overflow, on the line", [2]float64{0, 0}, [2]float64{1e200, 1e200}, [2]float64{3e200, 3e200}, 0},
		{"a zero factor", [2]float64{0, 0}, [2]float64{1e-200, 0}, [2]float64{5e-201, 0}, 0},
	} {
		if got := Orient(tc.a, tc.b, tc.c); got != tc.want {
			t.Errorf("%s: Orient(%v, %v, %v) = %d, want %d", tc.name, tc.a, tc.b, tc.c, got, tc.want)
		}
		if got := Orient(tc.b, tc.a, tc.c); got != -tc.want {
			t.Errorf("%s, a and b swapped: %d, want %d", tc.name, got, -tc.want)
		}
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
