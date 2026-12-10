// Package robust holds geometric predicates whose results are exact for any
// float64 input. A predicate computed in plain float64 can return the wrong
// sign for points that are on one line or nearly so, which is the common
// case along a border: a vertex on its neighbour's edge, or two edges of one
// meridian. The pipeline's coverage analysis and its simplifier both decide
// topology with these predicates, so they must not be wrong there.
package robust

import "math/big"

// orientErrorBound is Shewchuk's bound (3 + 16ε)ε on the relative error of
// the float64 determinant in Orient, with ε = 2^-53.
const orientErrorBound = 3.3306690738754716e-16

// Orient returns the sign of the area of the triangle a, b, c: +1 when c is
// to the left of the line from a to b, -1 when it is to the right and 0 when
// the three points are on one line.
//
// float64 decides whenever its error bound allows; rational arithmetic
// decides the rest.
func Orient(a, b, c [2]float64) int {
	// The conversions keep the compiler from fusing a product into the
	// subtraction that follows, which the error bound does not cover.
	left := float64((a[0] - c[0]) * (b[1] - c[1]))
	right := float64((a[1] - c[1]) * (b[0] - c[0]))
	det := left - right
	var sum float64
	switch {
	case left > 0 && right > 0:
		sum = left + right
	case left < 0 && right < 0:
		sum = -left - right
	default:
		return sign(det)
	}
	if bound := orientErrorBound * sum; det >= bound || -det >= bound {
		return sign(det)
	}
	l := new(big.Rat).Mul(sub(a[0], c[0]), sub(b[1], c[1]))
	r := new(big.Rat).Mul(sub(a[1], c[1]), sub(b[0], c[0]))
	return l.Cmp(r)
}

// OnSegment reports whether p lies on the closed segment from a to b.
func OnSegment(a, b, p [2]float64) bool {
	return Orient(a, b, p) == 0 &&
		min(a[0], b[0]) <= p[0] && p[0] <= max(a[0], b[0]) &&
		min(a[1], b[1]) <= p[1] && p[1] <= max(a[1], b[1])
}

func sub(x, y float64) *big.Rat {
	return new(big.Rat).Sub(new(big.Rat).SetFloat64(x), new(big.Rat).SetFloat64(y))
}

func sign(v float64) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}
