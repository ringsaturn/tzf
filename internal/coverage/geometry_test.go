package coverage

import (
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/ringsaturn/tzf/v2/internal/geom"
	"github.com/ringsaturn/tzf/v2/internal/robust"
)

// signedArea is the shoelace area of a closed ring, positive when it runs
// counter-clockwise.
func signedArea(ring [][2]float64) float64 {
	sum := 0.0
	for i := 0; i+1 < len(ring); i++ {
		sum += ring[i][0]*ring[i+1][1] - ring[i+1][0]*ring[i][1]
	}
	return sum / 2
}

// exactAreaSign is the sign of the area of a closed ring in rational
// arithmetic: float64 cannot tell which way a sliver runs.
func exactAreaSign(ring [][2]float64) int {
	sum := new(big.Rat)
	for i := 0; i+1 < len(ring); i++ {
		sum.Add(sum, new(big.Rat).Mul(rat(ring[i][0]), rat(ring[i+1][1])))
		sum.Sub(sum, new(big.Rat).Mul(rat(ring[i+1][0]), rat(ring[i][1])))
	}
	return sum.Sign()
}

// inRing reports whether p is inside a closed ring, by counting crossings of
// the ray to the right. The tests keep p off the edges.
func inRing(ring [][2]float64, p [2]float64) bool {
	inside := false
	for i := 0; i+1 < len(ring); i++ {
		a, b := ring[i], ring[i+1]
		if (a[1] > p[1]) != (b[1] > p[1]) && p[0] < a[0]+(p[1]-a[1])*(b[0]-a[0])/(b[1]-a[1]) {
			inside = !inside
		}
	}
	return inside
}

func inRegion(region Region, p [2]float64) bool {
	if !inRing(region.Exterior, p) {
		return false
	}
	for _, hole := range region.Holes {
		if inRing(hole, p) {
			return false
		}
	}
	return true
}

func sortedZones(region Region) string {
	zones := slices.Clone(region.Zones)
	slices.Sort(zones)
	return strings.Join(zones, "+")
}

// requireGeometry checks what holds for the rings of every region: they are
// closed, the exterior runs counter-clockwise and the holes clockwise, they
// enclose the reported plane area, the reported bounds are theirs and the
// reported point is inside.
func requireGeometry(t *testing.T, report *Report) {
	t.Helper()
	for _, region := range report.Regions {
		// A region thinner than float64 resolves has rings that rounding
		// can flatten, and no point to report.
		thin := region.SquareDegrees < 1e-9
		rings := append([][][2]float64{region.Exterior}, region.Holes...)
		area := 0.0
		for i, ring := range rings {
			if len(ring) < 2 || ring[0] != ring[len(ring)-1] {
				t.Fatalf("%v: ring %d is not closed: %v", region, i, ring)
			}
			if sign := exactAreaSign(ring); !thin && (len(ring) < 4 || (i == 0) != (sign > 0)) {
				t.Fatalf("%v: ring %d has an area of sign %d: %v", region, i, sign, ring)
			}
			area += signedArea(ring)
		}
		if math.Abs(area-region.SquareDegrees) > 1e-9*max(1, area) {
			t.Fatalf("%v: rings enclose %v, region reports %v", region, area, region.SquareDegrees)
		}
		lo, hi := region.Exterior[0], region.Exterior[0]
		for _, p := range region.Exterior {
			lo = [2]float64{min(lo[0], p[0]), min(lo[1], p[1])}
			hi = [2]float64{max(hi[0], p[0]), max(hi[1], p[1])}
		}
		if lo != region.Min || hi != region.Max {
			t.Fatalf("%v: bounds %v %v, rings span %v %v", region, region.Min, region.Max, lo, hi)
		}
		if !thin && !inRegion(region, region.At) {
			t.Fatalf("%v: the reported point is outside the rings", region)
		}
	}
}

func requireRing(t *testing.T, got [][2]float64, want ...[2]float64) {
	t.Helper()
	if !slices.Equal(got, append(want, want[0])) {
		t.Fatalf("ring = %v, want %v closed", got, want)
	}
}

func TestRegion_GapRing(t *testing.T) {
	// Four boxes around the cell from 1,1 to 2,2. Its sides are parts of
	// longer edges of the boxes.
	polygons := []Polygon{
		box("Bottom", 0, 0, 3, 1),
		box("Top", 0, 2, 3, 3),
		box("Left", 0, 1, 1, 2),
		box("Right", 2, 1, 3, 2),
	}
	report := Analyze(polygons, rect(0, 0, 3, 3))
	requireRegions(t, report, 1)
	requireGeometry(t, report)
	gap := report.Regions[0]
	if gap.Layers != 0 || len(gap.Holes) != 0 {
		t.Fatalf("region = %+v", gap)
	}
	requireRing(t, gap.Exterior, [2]float64{1, 1}, [2]float64{2, 1}, [2]float64{2, 2}, [2]float64{1, 2})
}

func TestRegion_OverlapRing(t *testing.T) {
	// The overlap has two corners where the boxes' edges cross.
	polygons := []Polygon{box("A", 0, 0, 2, 2), box("B", 1, 1, 3, 3)}
	report := Analyze(polygons, rect(0, 0, 3, 3))
	requireRegions(t, report, 3)
	requireGeometry(t, report)
	overlaps := report.Overlaps()
	if len(overlaps) != 1 || sortedZones(overlaps[0]) != "A+B" {
		t.Fatalf("overlaps = %v", overlaps)
	}
	requireRing(t, overlaps[0].Exterior, [2]float64{1, 1}, [2]float64{2, 1}, [2]float64{2, 2}, [2]float64{1, 2})

	gaps := report.Gaps()
	if len(gaps) != 2 {
		t.Fatalf("gaps = %v", gaps)
	}
	slices.SortFunc(gaps, func(a, b Region) int { return int(a.Min[0] - b.Min[0]) })
	requireRing(t, gaps[0].Exterior, [2]float64{0, 2}, [2]float64{1, 2}, [2]float64{1, 3}, [2]float64{0, 3})
	requireRing(t, gaps[1].Exterior, [2]float64{2, 0}, [2]float64{3, 0}, [2]float64{3, 1}, [2]float64{2, 1})
}

func TestRegion_Holes(t *testing.T) {
	t.Run("overlap", func(t *testing.T) {
		// B is a frame lying on A.
		frame := box("B", 2, 2, 8, 8)
		frame.Holes = [][][2]float64{{{4, 4}, {6, 4}, {6, 6}, {4, 6}}}
		report := Analyze([]Polygon{box("A", 0, 0, 10, 10), frame}, rect(0, 0, 10, 10))
		requireRegions(t, report, 1)
		requireGeometry(t, report)
		overlap := report.Regions[0]
		if overlap.Layers != 2 || len(overlap.Holes) != 1 || !near(overlap.SquareDegrees, 32) {
			t.Fatalf("region = %+v", overlap)
		}
		requireRing(t, overlap.Exterior, [2]float64{2, 2}, [2]float64{8, 2}, [2]float64{8, 8}, [2]float64{2, 8})
		requireRing(t, overlap.Holes[0], [2]float64{4, 4}, [2]float64{4, 6}, [2]float64{6, 6}, [2]float64{6, 4})
	})
	t.Run("gap", func(t *testing.T) {
		// Two islands in a domain nothing else covers.
		polygons := []Polygon{box("East", 6, 6, 8, 8), box("West", 1, 1, 3, 3)}
		report := Analyze(polygons, rect(0, 0, 10, 10))
		requireRegions(t, report, 1)
		requireGeometry(t, report)
		gap := report.Regions[0]
		if gap.Layers != 0 || len(gap.Holes) != 2 || !near(gap.SquareDegrees, 92) {
			t.Fatalf("region = %+v", gap)
		}
		requireRing(t, gap.Exterior, [2]float64{0, 0}, [2]float64{10, 0}, [2]float64{10, 10}, [2]float64{0, 10})
		requireRing(t, gap.Holes[0], [2]float64{1, 1}, [2]float64{1, 3}, [2]float64{3, 3}, [2]float64{3, 1})
		requireRing(t, gap.Holes[1], [2]float64{6, 6}, [2]float64{6, 8}, [2]float64{8, 8}, [2]float64{8, 6})
	})
	t.Run("island touching the boundary", func(t *testing.T) {
		// The island's corner is on the domain's side: the gap has one
		// boundary that passes through that point twice.
		diamond := Polygon{Name: "D", Exterior: [][2]float64{{0, 5}, {2, 3}, {4, 5}, {2, 7}}}
		report := Analyze([]Polygon{diamond}, rect(0, 0, 10, 10))
		requireRegions(t, report, 1)
		requireGeometry(t, report)
		gap := report.Regions[0]
		if len(gap.Holes) != 0 || !near(gap.SquareDegrees, 92) {
			t.Fatalf("region = %+v", gap)
		}
		requireRing(t, gap.Exterior,
			[2]float64{0, 0}, [2]float64{10, 0}, [2]float64{10, 10}, [2]float64{0, 10},
			[2]float64{0, 5}, [2]float64{2, 7}, [2]float64{4, 5}, [2]float64{2, 3}, [2]float64{0, 5})
	})
}

func TestRegion_CrossingVertex(t *testing.T) {
	// The triangles' sides cross where no input vertex is; one of the
	// points has coordinates float64 cannot hold.
	polygons := []Polygon{
		{Name: "A", Exterior: [][2]float64{{0, 0}, {3, 0}, {0, 1}}},
		{Name: "B", Exterior: [][2]float64{{1, -1}, {2, 2}, {1, 2}}},
	}
	report := Analyze(polygons, rect(-1, -1, 4, 3))
	requireGeometry(t, report)
	overlaps := report.Overlaps()
	if len(overlaps) != 1 {
		t.Fatalf("overlaps = %v", overlaps)
	}
	// The side from 3,0 to 0,1 meets the side from 1,-1 to 2,2 at 1.5,0.5
	// and the line x=1 at 1,2/3; the side from 0,0 to 3,0 meets them at
	// 4/3,0 and 1,0.
	want := [][2]float64{{1, 0}, {4.0 / 3, 0}, {1.5, 0.5}, {1, 2.0 / 3}, {1, 0}}
	got := overlaps[0].Exterior
	if len(got) != len(want) {
		t.Fatalf("ring = %v, want %v", got, want)
	}
	for i := range want {
		if math.Abs(got[i][0]-want[i][0]) > 1e-15 || math.Abs(got[i][1]-want[i][1]) > 1e-15 {
			t.Fatalf("ring = %v, want %v", got, want)
		}
	}
}

func TestRegion_SplitByZones(t *testing.T) {
	domain := rect(0, 0, 4, 2)
	zonesOf := func(report *Report) []string {
		var out []string
		for _, region := range report.Regions {
			out = append(out, fmt.Sprintf("%s:%g", sortedZones(region), region.SquareDegrees))
		}
		slices.Sort(out)
		return out
	}

	t.Run("border inside an overlap", func(t *testing.T) {
		// A lies on B and C. The cover count is two everywhere; the border
		// between B and C separates two different intersections.
		polygons := []Polygon{box("A", 0, 0, 4, 2), box("B", 0, 0, 2, 2), box("C", 2, 0, 4, 2)}
		report := Analyze(polygons, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+B:4", "A+C:4"}) {
			t.Fatalf("regions = %v", got)
		}
		for _, region := range report.Regions {
			if sortedZones(region) == "A+B" {
				requireRing(t, region.Exterior, [2]float64{0, 0}, [2]float64{2, 0}, [2]float64{2, 2}, [2]float64{0, 2})
			} else {
				requireRing(t, region.Exterior, [2]float64{2, 0}, [2]float64{4, 0}, [2]float64{4, 2}, [2]float64{2, 2})
			}
		}
	})
	t.Run("border with different vertices on its sides", func(t *testing.T) {
		// B has a vertex on the border that C does not have, so no edge of
		// the border is the same in both rings.
		b := Polygon{Name: "B", Exterior: [][2]float64{{0, 0}, {2, 0}, {2, 1}, {2, 2}, {0, 2}}}
		report := Analyze([]Polygon{box("A", 0, 0, 4, 2), b, box("C", 2, 0, 4, 2)}, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+B:4", "A+C:4"}) {
			t.Fatalf("regions = %v", got)
		}
	})
	t.Run("border crossing the overlap's boundary", func(t *testing.T) {
		// B and C tile the domain; A lies across their border, whose ends
		// are inside A's sides.
		polygons := []Polygon{box("A", 1, 0.5, 3, 1.5), box("B", 0, 0, 2, 2), box("C", 2, 0, 4, 2)}
		report := Analyze(polygons, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+B:1", "A+C:1"}) {
			t.Fatalf("regions = %v", got)
		}
		for _, region := range report.Regions {
			if sortedZones(region) == "A+B" {
				requireRing(t, region.Exterior, [2]float64{1, 0.5}, [2]float64{2, 0.5}, [2]float64{2, 1.5}, [2]float64{1, 1.5})
			}
		}
	})
	t.Run("slanted border", func(t *testing.T) {
		// The border meets A's sides where neither ring has a vertex.
		b := Polygon{Name: "B", Exterior: [][2]float64{{0, 0}, {1, 0}, {3, 2}, {0, 2}}}
		c := Polygon{Name: "C", Exterior: [][2]float64{{1, 0}, {4, 0}, {4, 2}, {3, 2}}}
		report := Analyze([]Polygon{box("A", 0, 0.5, 4, 1.5), b, c}, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+B:2", "A+C:2"}) {
			t.Fatalf("regions = %v", got)
		}
	})
	t.Run("two polygons of one zone", func(t *testing.T) {
		// The border between two polygons of the same zone separates
		// nothing.
		polygons := []Polygon{box("A", 0, 0, 4, 2), box("B", 0, 0, 2, 2), box("B", 2, 0, 4, 2)}
		report := Analyze(polygons, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+B:8"}) {
			t.Fatalf("regions = %v", got)
		}
		requireRing(t, report.Regions[0].Exterior, [2]float64{0, 0}, [2]float64{4, 0}, [2]float64{4, 2}, [2]float64{0, 2})
	})
	t.Run("border next to an overlap", func(t *testing.T) {
		// The border between B and C ends on the overlap's boundary from
		// outside. The overlap is one region.
		polygons := []Polygon{
			box("A", 0, 1, 4, 2),
			box("D", 0, 1, 4, 2),
			box("B", 0, 0, 2, 1),
			box("C", 2, 0, 4, 1),
		}
		report := Analyze(polygons, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+D:4"}) {
			t.Fatalf("regions = %v", got)
		}
		requireRing(t, report.Regions[0].Exterior, [2]float64{0, 1}, [2]float64{4, 1}, [2]float64{4, 2}, [2]float64{0, 2})
	})
	t.Run("three layers", func(t *testing.T) {
		// Under A and D the border between B and C separates two triple
		// intersections.
		polygons := []Polygon{
			box("A", 0, 0, 4, 2), box("D", 1, 0, 3, 2),
			box("B", 0, 0, 2, 2), box("C", 2, 0, 4, 2),
		}
		report := Analyze(polygons, domain)
		requireGeometry(t, report)
		if got := zonesOf(report); !slices.Equal(got, []string{"A+B+D:2", "A+B:2", "A+C+D:2", "A+C:2"}) {
			t.Fatalf("regions = %v", got)
		}
	})
}

func TestAnalyzeScaled_RingsInDegrees(t *testing.T) {
	const scale = 1e5
	polygons := []Polygon{box("A", 0, 0, 2e5, 2e5), box("B", 1e5, 1e5, 3e5, 3e5)}
	report := AnalyzeScaled(polygons, rect(0, 0, 3, 3).Scale(scale), scale)
	requireRegions(t, report, 3)
	requireGeometry(t, report)
	overlap := report.Overlaps()[0]
	requireRing(t, overlap.Exterior, [2]float64{1, 1}, [2]float64{2, 1}, [2]float64{2, 2}, [2]float64{1, 2})
}

// Every point of the domain is in exactly the region its cover says: none
// where one polygon covers it, otherwise one region with that count and
// those polygons. Coordinates on a coarse grid make borders coincide, touch
// and cross in every way.
func TestRegion_RandomPolygonsMatchPointQueries(t *testing.T) {
	const size = 8
	rng := rand.New(rand.NewPCG(5, 6))
	corner := func() [2]float64 { return [2]float64{float64(rng.IntN(size + 1)), float64(rng.IntN(size + 1))} }
	for round := range 400 {
		var polygons []Polygon
		for n := 1 + rng.IntN(7); n > 0; n-- {
			name := string(rune('A' + len(polygons)))
			if rng.IntN(3) == 0 {
				x0, y0 := rng.IntN(size), rng.IntN(size)
				x1, y1 := x0+1+rng.IntN(size-x0), y0+1+rng.IntN(size-y0)
				polygons = append(polygons, box(name, float64(x0), float64(y0), float64(x1), float64(y1)))
				continue
			}
			a, b, c := corner(), corner(), corner()
			if (b[0]-a[0])*(c[1]-a[1]) == (b[1]-a[1])*(c[0]-a[0]) {
				continue
			}
			polygons = append(polygons, Polygon{Name: name, Exterior: [][2]float64{a, b, c}})
		}
		report := Analyze(polygons, rect(0, 0, size, size))
		requireGeometry(t, report)

		built := make([]*geom.Polygon, len(polygons))
		for i, polygon := range polygons {
			ring := make([]geom.Point, len(polygon.Exterior))
			for j, p := range polygon.Exterior {
				ring[j] = geom.Point{X: p[0], Y: p[1]}
			}
			built[i] = geom.NewPolygon(ring, nil)
		}
		for range 300 {
			p := [2]float64{rng.Float64() * size, rng.Float64() * size}
			var names []string
			for i, polygon := range built {
				if polygon.ContainsPoint(geom.Point{X: p[0], Y: p[1]}) {
					names = append(names, polygons[i].Name)
				}
			}
			var found []Region
			for _, region := range report.Regions {
				if inRegion(region, p) {
					found = append(found, region)
				}
			}
			if len(names) == 1 {
				if len(found) != 0 {
					t.Fatalf("round %d: %v is covered once and in %v", round, p, found)
				}
				continue
			}
			if len(found) != 1 || found[0].Layers != len(names) || sortedZones(found[0]) != strings.Join(names, "+") {
				t.Fatalf("round %d: %v is covered by %v and in %v", round, p, names, found)
			}
		}
	}
}

// Borders that nearly coincide and meet at angles float64 arithmetic cannot
// resolve: polygons whose vertices are one step off a coarse grid. The step
// is a float32 step around 100°E 40°N, which is what the pipeline's model
// stores, or a float64 step, the smallest difference an input can have at
// all. Polygons in general position run alongside.
func TestRegion_RandomFloatPolygonsMatchPointQueries(t *testing.T) {
	const size = 4
	rounds := 45
	if testing.Short() {
		rounds = 15
	}
	rng := rand.New(rand.NewPCG(7, 8))
	step32 := func(v float32) float64 {
		switch rng.IntN(4) {
		case 0:
			v = math.Nextafter32(v, v+1)
		case 1:
			v = math.Nextafter32(v, v-1)
		}
		return float64(v)
	}
	step64 := func(v float64) float64 {
		switch rng.IntN(4) {
		case 0:
			return math.Nextafter(v, v+1)
		case 1:
			return math.Nextafter(v, v-1)
		}
		return v
	}
	for round := range rounds {
		west, south := 100.0, 40.0
		free := func() [2]float64 {
			return [2]float64{west + rng.Float64()*size, south + rng.Float64()*size}
		}
		corner := free
		switch round % 3 {
		case 1:
			corner = func() [2]float64 {
				return [2]float64{step32(float32(west) + float32(rng.IntN(size+1))), step32(float32(south) + float32(rng.IntN(size+1)))}
			}
		case 2:
			// Away from zero: next to it a float64 step is 5e-324, and the
			// finder's point-in-polygon test, which names the zones, is not
			// made for edges of that length.
			west, south = 1, 1
			corner = func() [2]float64 {
				return [2]float64{step64(west + float64(rng.IntN(size+1))), step64(south + float64(rng.IntN(size+1)))}
			}
		}
		var polygons []Polygon
		var built []*geom.Polygon
		for n := 2 + rng.IntN(12); len(polygons) < n; {
			a, b, c := corner(), corner(), corner()
			if robust.Orient(a, b, c) == 0 {
				continue
			}
			polygons = append(polygons, Polygon{Name: fmt.Sprintf("%02d", len(polygons)), Exterior: [][2]float64{a, b, c}})
			built = append(built, geom.NewPolygon([]geom.Point{{X: a[0], Y: a[1]}, {X: b[0], Y: b[1]}, {X: c[0], Y: c[1]}}, nil))
		}
		report := Analyze(polygons, rect(west, south, west+size, south+size))
		requireGeometry(t, report)
		for range 60 {
			p := free()
			var names []string
			near := false
			for i, polygon := range polygons {
				// The borders are a step apart; a point closer than that to
				// one says nothing.
				for j := range 3 {
					a, b := polygon.Exterior[j], polygon.Exterior[(j+1)%3]
					cross := (b[0]-a[0])*(p[1]-a[1]) - (b[1]-a[1])*(p[0]-a[0])
					near = near || math.Abs(cross) < 1e-4*math.Hypot(b[0]-a[0], b[1]-a[1])
				}
				if built[i].ContainsPoint(geom.Point{X: p[0], Y: p[1]}) {
					names = append(names, polygon.Name)
				}
			}
			if near {
				continue
			}
			var found []Region
			for _, region := range report.Regions {
				if inRegion(region, p) {
					found = append(found, region)
				}
			}
			if len(names) == 1 {
				if len(found) != 0 {
					t.Fatalf("round %d: %v is covered once and in %v", round, p, found)
				}
				continue
			}
			if len(found) != 1 || found[0].Layers != len(names) || sortedZones(found[0]) != strings.Join(names, "+") {
				t.Fatalf("round %d: %v is covered by %v and in %v", round, p, names, found)
			}
		}
	}
}

// Edges one float64 step off the lines x=2 and x=4 rise by more than 1e15
// per unit of longitude, and other edges cross them. A crossing's longitude
// is rounded before float64 can use it, so the float64 latitude of such an
// edge there is off by whole degrees: far more than the fixed filter that
// tells float64 when to leave the order of two pieces to exact arithmetic.
// The sweep has to widen the filter by the slope.
func TestRegion_SteepPiecesAtRoundedLongitudes(t *testing.T) {
	triangles := [][3][2]float64{
		{{0.9999999999999999, 4.999999999999999}, {1, 4.999999999999999}, {5.000000000000001, 2}},
		{{3, 1}, {2.9999999999999996, 0.9999999999999999}, {4, 3}},
		{{4.000000000000001, 2.0000000000000004}, {3.9999999999999996, 4}, {0.9999999999999999, 2}},
		{{2, 5}, {3.9999999999999996, 5}, {2.0000000000000004, 1.0000000000000002}},
		{{5.000000000000001, 2.0000000000000004}, {2, 0.9999999999999999}, {2, 3.0000000000000004}},
		{{1, 1.0000000000000002}, {4.000000000000001, 4.000000000000001}, {2.0000000000000004, 3}},
		{{3.9999999999999996, 2}, {5, 1}, {4.000000000000001, 0.9999999999999999}},
		{{2, 2.9999999999999996}, {0.9999999999999999, 1}, {2.0000000000000004, 4.999999999999999}},
	}
	var polygons []Polygon
	for i, triangle := range triangles {
		polygons = append(polygons, Polygon{Name: fmt.Sprintf("%02d", i), Exterior: triangle[:]})
	}
	report := Analyze(polygons, rect(1, 1, 5, 5))
	requireGeometry(t, report)
	if len(report.Gaps()) == 0 || len(report.Overlaps()) == 0 {
		t.Fatalf("report = %v", report)
	}
}

func TestSubdivide(t *testing.T) {
	// pieces lists the pieces as "x,y-x,y:weight", crossings rounded.
	pieces := func(arr *arrangement) []string {
		var out []string
		for key, l := range arr.pieces {
			a, b := arr.vertices[key[0]].p, arr.vertices[key[1]].p
			out = append(out, fmt.Sprintf("%g,%g-%g,%g:%d", a[0], a[1], b[0], b[1], l.weight))
		}
		slices.Sort(out)
		return out
	}
	require := func(t *testing.T, arr *arrangement, want ...string) {
		t.Helper()
		if got := pieces(arr); !slices.Equal(got, want) {
			t.Fatalf("pieces = %v, want %v", got, want)
		}
	}
	t.Run("crossing", func(t *testing.T) {
		net := make(map[edge]load)
		addEdge(net, point{0, 0}, point{2, 2}, 1)
		addEdge(net, point{0, 2}, point{2, 0}, 1)
		arr := subdivide(net)
		require(t, arr, "0,0-1,1:1", "0,2-1,1:1", "1,1-2,0:1", "1,1-2,2:1")
		// float64 holds this crossing, so it is an input point.
		if len(arr.crossings) != 0 {
			t.Fatalf("crossings = %v", arr.crossings)
		}
	})
	t.Run("crossing float64 cannot hold", func(t *testing.T) {
		net := make(map[edge]load)
		addEdge(net, point{0, 0}, point{3, 1}, 1)
		addEdge(net, point{1, 0}, point{1, 1}, 1)
		addEdge(net, point{0, 1}, point{2, -1.0 / 3}, 1)
		arr := subdivide(net)
		// The first two edges cross at 1,1/3. The third passes one float64
		// step from that point: its end is the rounded -1/3. It crosses the
		// two others in two more points, a hair apart.
		if len(arr.crossings) != 3 || len(arr.pieces) != 9 {
			t.Fatalf("%d crossings, pieces = %v", len(arr.crossings), pieces(arr))
		}
		for _, id := range arr.crossings {
			v := arr.vertices[id]
			if math.Abs(v.p[0]-1) > 1e-15 || math.Abs(v.p[1]-1.0/3) > 1e-15 {
				t.Fatalf("crossing at %v", v.p)
			}
		}
	})
	t.Run("three edges through one point", func(t *testing.T) {
		net := make(map[edge]load)
		addEdge(net, point{0, 0}, point{3, 1}, 1)
		addEdge(net, point{0, 1}, point{3, 0}, 1)
		addEdge(net, point{1.5, 0}, point{1.5, 1}, 1)
		arr := subdivide(net)
		// 1.5,0.5 is the same vertex for all three pairs.
		if len(arr.pieces) != 6 || len(arr.vertices) != 7 {
			t.Fatalf("%d vertices, pieces = %v", len(arr.vertices), pieces(arr))
		}
	})
	t.Run("end inside an edge", func(t *testing.T) {
		net := make(map[edge]load)
		addEdge(net, point{0, 0}, point{4, 0}, 1)
		addEdge(net, point{1, 0}, point{1, 3}, 1)
		require(t, subdivide(net), "0,0-1,0:1", "1,0-1,3:1", "1,0-4,0:1")
	})
	t.Run("opposite edges on one line", func(t *testing.T) {
		// One edge against two that cover it and reach further.
		net := make(map[edge]load)
		addEdge(net, point{1, 1}, point{3, 3}, 1)
		addEdge(net, point{2, 2}, point{0, 0}, 1)
		addEdge(net, point{4, 4}, point{2, 2}, 1)
		require(t, subdivide(net), "0,0-1,1:-1", "3,3-4,4:-1")
	})
	t.Run("borders stay", func(t *testing.T) {
		net := make(map[edge]load)
		addEdge(net, point{1, 1}, point{3, 3}, 1)
		addEdge(net, point{1, 3}, point{3, 1}, 1)
		net[edge{ax: 1, ay: 1, bx: 3, by: 3}] = load{weight: 1, border: true}
		addEdge(net, point{3, 3}, point{1, 1}, 1)
		require(t, subdivide(net), "1,1-2,2:0", "1,3-2,2:1", "2,2-3,1:1", "2,2-3,3:0")
	})
}

func TestCompareDirections(t *testing.T) {
	o := &vertex{p: point{1, 1}}
	// Counter-clockwise from the direction of increasing first coordinate.
	// One direction leads to a point with rational coordinates.
	around := []*vertex{
		{p: point{2, 1}}, {p: point{3, 2}}, {p: point{2, 2}}, {p: point{1, 5}}, {p: point{0, 2}},
		{p: point{0, 1}}, {p: point{-1, 0}}, {p: point{1, 0}},
		{p: point{4.0 / 3, 0}, x: big.NewRat(4, 3), y: new(big.Rat)},
		{p: point{2, 0}}, {p: point{5, 0.5}},
	}
	for i, p := range around {
		for j, q := range around {
			got := compareDirections(o, p, q)
			if (got < 0) != (i < j) || (got > 0) != (i > j) {
				t.Fatalf("compare(%v, %v) = %d", p.p, q.p, got)
			}
		}
	}
}
