package coverage

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/ringsaturn/tzf/v2/internal/embedbin"
	"github.com/ringsaturn/tzf/v2/internal/geom"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
	"github.com/ringsaturn/tzf/v2/internal/robust"
)

func box(name string, x0, y0, x1, y1 float64) Polygon {
	return Polygon{Name: name, Exterior: [][2]float64{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}}}
}

func rect(x0, y0, x1, y1 float64) Rect {
	return Rect{Min: [2]float64{x0, y0}, Max: [2]float64{x1, y1}}
}

func near(got, want float64) bool {
	return math.Abs(got-want) <= 1e-9*max(1, math.Abs(want))
}

// areaByLayers sums the plane area of the regions per cover count.
func areaByLayers(report *Report) map[int]float64 {
	out := make(map[int]float64)
	for _, region := range report.Regions {
		out[region.Layers] += region.SquareDegrees
	}
	return out
}

func requireRegions(t *testing.T, report *Report, want int) {
	t.Helper()
	if len(report.Regions) != want {
		for _, region := range report.Regions {
			t.Log(region)
		}
		t.Fatalf("got %d regions, want %d", len(report.Regions), want)
	}
}

func TestAnalyze_TilingHasNoRegions(t *testing.T) {
	// C's bottom edge is one edge where A and B put two: a border whose two
	// sides use different vertices on the same line is still closed.
	polygons := []Polygon{
		box("A", 0, 0, 1, 1),
		box("B", 1, 0, 2, 1),
		box("C", 0, 1, 2, 2),
	}
	report := Analyze(polygons, rect(0, 0, 2, 2))
	requireRegions(t, report, 0)
	if report.Edges != 12 {
		t.Fatalf("edges = %d, want 12", report.Edges)
	}
	// Only the A|B border is the same edge in both rings.
	if report.Unpaired != 10 {
		t.Fatalf("unpaired = %d, want 10", report.Unpaired)
	}
}

func TestAnalyze_Gap(t *testing.T) {
	polygons := []Polygon{box("A", 0, 0, 1, 1), box("B", 1.25, 0, 2, 1)}
	report := Analyze(polygons, rect(0, 0, 2, 1))
	requireRegions(t, report, 1)
	gap := report.Regions[0]
	if gap.Layers != 0 || !near(gap.SquareDegrees, 0.25) || len(gap.Zones) != 0 {
		t.Fatalf("unexpected gap: %v", gap)
	}
	if gap.Min != [2]float64{1, 0} || gap.Max != [2]float64{1.25, 1} {
		t.Fatalf("unexpected bounds: %v", gap)
	}
	if gap.At[0] <= 1 || gap.At[0] >= 1.25 || gap.At[1] <= 0 || gap.At[1] >= 1 {
		t.Fatalf("point outside the gap: %v", gap)
	}
	if gap.At[0] == 1.125 || gap.At[1] == 0.5 {
		t.Fatalf("point on the gap's centre lines, where a border could run: %v", gap)
	}
	if len(report.Gaps()) != 1 || len(report.Overlaps()) != 0 {
		t.Fatalf("gaps=%d overlaps=%d", len(report.Gaps()), len(report.Overlaps()))
	}
}

func TestAnalyze_Overlap(t *testing.T) {
	polygons := []Polygon{box("A", 0, 0, 1.5, 1), box("B", 1, 0, 2, 1)}
	report := Analyze(polygons, rect(0, 0, 2, 1))
	requireRegions(t, report, 1)
	overlap := report.Regions[0]
	if overlap.Layers != 2 || !near(overlap.SquareDegrees, 0.5) || !slices.Equal(overlap.Zones, []string{"A", "B"}) {
		t.Fatalf("unexpected overlap: %v", overlap)
	}
	if len(report.Gaps()) != 0 || len(report.Overlaps()) != 1 {
		t.Fatalf("gaps=%d overlaps=%d", len(report.Gaps()), len(report.Overlaps()))
	}
}

// A border vertex that only one side has, a millionth of a degree off the
// other side's edge, is the sliver the pipeline's vertex snapping exists to
// prevent. It is a gap or an overlap depending on the side it is off to.
func TestAnalyze_SliverFromUnsharedVertex(t *testing.T) {
	for _, tc := range []struct {
		name   string
		off    float64
		layers int
		zones  []string
	}{
		{"gap", 1e-6, 0, nil},
		{"overlap", -1e-6, 2, []string{"Lower", "Upper"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			polygons := []Polygon{
				box("Lower", 0, -1, 2, 0),
				{Name: "Upper", Exterior: [][2]float64{{0, 0}, {1, tc.off}, {2, 0}, {2, 1}, {0, 1}}},
			}
			report := Analyze(polygons, rect(0, -1, 2, 1))
			requireRegions(t, report, 1)
			sliver := report.Regions[0]
			if sliver.Layers != tc.layers || !near(sliver.SquareDegrees, 1e-6) || !slices.Equal(sliver.Zones, tc.zones) {
				t.Fatalf("unexpected sliver: %v", sliver)
			}
		})
	}
}

func TestAnalyze_SlantedBorderWithDifferentVertices(t *testing.T) {
	polygons := []Polygon{
		{Name: "Below", Exterior: [][2]float64{{0, 0}, {2, 0}, {2, 2}}},
		{Name: "Above", Exterior: [][2]float64{{0, 0}, {0.5, 0.5}, {1.25, 1.25}, {2, 2}, {0, 2}}},
	}
	requireRegions(t, Analyze(polygons, rect(0, 0, 2, 2)), 0)
}

func TestAnalyze_HoleAndEnclave(t *testing.T) {
	outer := Polygon{
		Name:     "Outer",
		Exterior: [][2]float64{{0, 0}, {3, 0}, {3, 3}, {0, 3}},
		Holes:    [][][2]float64{{{1, 1}, {1, 2}, {2, 2}, {2, 1}}},
	}
	domain := rect(0, 0, 3, 3)

	t.Run("empty hole", func(t *testing.T) {
		report := Analyze([]Polygon{outer}, domain)
		requireRegions(t, report, 1)
		if r := report.Regions[0]; r.Layers != 0 || !near(r.SquareDegrees, 1) || len(r.Zones) != 0 {
			t.Fatalf("unexpected region: %v", r)
		}
	})
	t.Run("filled hole", func(t *testing.T) {
		requireRegions(t, Analyze([]Polygon{outer, box("Inner", 1, 1, 2, 2)}, domain), 0)
	})
	t.Run("enclave larger than its hole", func(t *testing.T) {
		report := Analyze([]Polygon{outer, box("Inner", 1, 1, 2.5, 2)}, domain)
		requireRegions(t, report, 1)
		if r := report.Regions[0]; r.Layers != 2 || !near(r.SquareDegrees, 0.5) || !slices.Equal(r.Zones, []string{"Outer", "Inner"}) {
			t.Fatalf("unexpected region: %v", r)
		}
	})
}

func TestAnalyze_WindingAndClosureDoNotMatter(t *testing.T) {
	polygons := []Polygon{
		// clockwise and closed
		{Name: "A", Exterior: [][2]float64{{0, 0}, {0, 1}, {1, 1}, {1, 0}, {0, 0}}},
		box("B", 1, 0, 2, 1),
		{
			Name:     "C",
			Exterior: [][2]float64{{0, 1}, {0, 3}, {2, 3}, {2, 1}},
			// counter-clockwise hole
			Holes: [][][2]float64{{{0.5, 1.5}, {1.5, 1.5}, {1.5, 2.5}, {0.5, 2.5}, {0.5, 1.5}}},
		},
		{Name: "D", Exterior: [][2]float64{{0.5, 1.5}, {0.5, 2.5}, {1.5, 2.5}, {1.5, 1.5}}},
	}
	requireRegions(t, Analyze(polygons, rect(0, 0, 2, 3)), 0)
}

func TestAnalyze_DomainBorder(t *testing.T) {
	t.Run("gap at the border", func(t *testing.T) {
		report := Analyze([]Polygon{box("A", 0, 0, 1, 1)}, rect(0, 0, 1, 2))
		requireRegions(t, report, 1)
		if r := report.Regions[0]; r.Layers != 0 || !near(r.SquareDegrees, 1) {
			t.Fatalf("unexpected region: %v", r)
		}
	})
	t.Run("polygon past the border", func(t *testing.T) {
		report := Analyze([]Polygon{box("A", 0, -0.5, 1, 1)}, rect(0, 0, 1, 1))
		requireRegions(t, report, 1)
		if r := report.Regions[0]; r.Layers != 2 || !near(r.SquareDegrees, 0.5) || !slices.Equal(r.Zones, []string{"A", Outside}) {
			t.Fatalf("unexpected region: %v", r)
		}
	})
}

func TestAnalyze_CrossingBorders(t *testing.T) {
	// The triangle's long side crosses the box's bottom edge at (2, 2), in
	// the middle of both, and its left edge at (1, 3).
	polygons := []Polygon{
		{Name: "Triangle", Exterior: [][2]float64{{0, 0}, {4, 0}, {0, 4}}},
		box("Box", 1, 2, 3, 3.5),
	}
	report := Analyze(polygons, rect(0, 0, 4, 4))
	overlaps := report.Overlaps()
	if len(overlaps) != 1 || !near(overlaps[0].SquareDegrees, 0.5) || !slices.Equal(overlaps[0].Zones, []string{"Triangle", "Box"}) {
		t.Fatalf("unexpected overlaps: %v", overlaps)
	}
	// domain 16 - triangle 8 - box 3 + overlap 0.5
	if got := areaByLayers(report)[0]; !near(got, 5.5) {
		t.Fatalf("gap area = %v, want 5.5", got)
	}
}

func TestAnalyze_StackedPolygons(t *testing.T) {
	polygons := []Polygon{
		box("A", 0, 0, 2, 2),
		box("B", 0, 0, 2, 2),
		box("C", 1, 1, 3, 3),
	}
	report := Analyze(polygons, rect(0, 0, 3, 3))
	areas := areaByLayers(report)
	// A and B coincide; C adds a third layer on [1,2]².
	if !near(areas[2], 3) || !near(areas[3], 1) || !near(areas[0], 2) {
		t.Fatalf("unexpected areas: %v", areas)
	}
	for _, region := range report.Regions {
		if region.Layers != len(region.Zones) {
			t.Fatalf("layers and zones disagree: %v", region)
		}
	}
}

func TestAnalyze_AreaOnTheSphere(t *testing.T) {
	const degree = earthRadius * math.Pi / 180
	for _, lat := range []float64{0, 60} {
		polygons := []Polygon{box("A", 10, lat, 10.001, lat+0.001)}
		report := Analyze(polygons, rect(10, lat-1, 10.001, lat+1))
		var inside float64
		for _, region := range report.Regions {
			inside += region.Area
		}
		// The two gaps above and below the box and the box itself make up a
		// strip 0.001° wide and 2° tall.
		strip := degree * 0.001 * earthRadius * (math.Sin((lat+1)*math.Pi/180) - math.Sin((lat-1)*math.Pi/180))
		box := degree * 0.001 * earthRadius * (math.Sin((lat+0.001)*math.Pi/180) - math.Sin(lat*math.Pi/180))
		if want := strip - box; math.Abs(inside-want) > 1e-6*want {
			t.Fatalf("lat %v: gap area = %v, want %v", lat, inside, want)
		}
	}
}

// Rectangles on an integer grid meet in every degenerate way: shared edges,
// edges on one line with different ends, corners touching. The cover count of
// every unit cell is known exactly.
func TestAnalyze_RandomRectanglesMatchCellCounts(t *testing.T) {
	const size = 10
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 300 {
		var polygons []Polygon
		var cells [size][size]int
		for n := 1 + rng.IntN(8); n > 0; n-- {
			x0, y0 := rng.IntN(size), rng.IntN(size)
			x1, y1 := x0+1+rng.IntN(size-x0), y0+1+rng.IntN(size-y0)
			polygons = append(polygons, box("r", float64(x0), float64(y0), float64(x1), float64(y1)))
			for x := x0; x < x1; x++ {
				for y := y0; y < y1; y++ {
					cells[x][y]++
				}
			}
		}
		want := make(map[int]float64)
		for x := range size {
			for y := range size {
				if cells[x][y] != 1 {
					want[cells[x][y]]++
				}
			}
		}
		report := Analyze(polygons, rect(0, 0, size, size))
		got := areaByLayers(report)
		if len(got) != len(want) {
			t.Fatalf("round %d: got %v, want %v", round, got, want)
		}
		for layers, area := range want {
			if !near(got[layers], area) {
				t.Fatalf("round %d: got %v, want %v", round, got, want)
			}
		}
		for _, region := range report.Regions {
			if region.Layers != len(region.Zones) {
				t.Fatalf("round %d: layers and zones disagree: %v", round, region)
			}
		}
	}
}

// Triangles in general position cross each other all over. The areas are
// checked against counting on a fine grid.
func TestAnalyze_RandomTrianglesMatchSampling(t *testing.T) {
	const (
		size  = 4.0
		steps = 500
	)
	rng := rand.New(rand.NewPCG(3, 4))
	for round := range 20 {
		var polygons []Polygon
		for n := 2 + rng.IntN(5); n > 0; n-- {
			polygons = append(polygons, Polygon{Name: "t", Exterior: [][2]float64{
				{rng.Float64() * size, rng.Float64() * size},
				{rng.Float64() * size, rng.Float64() * size},
				{rng.Float64() * size, rng.Float64() * size},
			}})
		}
		want := make(map[int]float64)
		cell := size / steps
		for i := range steps {
			for j := range steps {
				p := [2]float64{(float64(i) + 0.5) * cell, (float64(j) + 0.5) * cell}
				layers := 0
				for _, polygon := range polygons {
					a, b, c := polygon.Exterior[0], polygon.Exterior[1], polygon.Exterior[2]
					if o := robust.Orient(a, b, p); o != 0 && o == robust.Orient(b, c, p) && o == robust.Orient(c, a, p) {
						layers++
					}
				}
				if layers != 1 {
					want[layers] += cell * cell
				}
			}
		}
		got := areaByLayers(Analyze(polygons, rect(0, 0, size, size)))
		for layers := 0; layers <= len(polygons); layers++ {
			if math.Abs(got[layers]-want[layers]) > 0.02 {
				t.Fatalf("round %d, %d layers: got %v, sampled %v", round, layers, got[layers], want[layers])
			}
		}
	}
}

// A .tzb stores degrees times 1e5 as integers. Analysed in those units a
// vertex on a slanted edge stays on it; divided by 1e5 first it would not.
func TestAnalyzeScaled_IntegerGrid(t *testing.T) {
	input := &embedbin.Expanded{
		Names: []string{"Below", "Above", "Short"},
		Polygons: [][]embedbin.ExpandedPolygon{
			{{Exterior: []geom.I32Point{{X: 100000, Y: 500000}, {X: 400000, Y: 500000}, {X: 400000, Y: 500003}}}},
			{{Exterior: []geom.I32Point{{X: 100000, Y: 500000}, {X: 200000, Y: 500001}, {X: 300000, Y: 500002}, {X: 400000, Y: 500003}, {X: 100000, Y: 500003}}}},
			{{Exterior: []geom.I32Point{{X: 100000, Y: 500003}, {X: 400000, Y: 500003}, {X: 400000, Y: 500005}, {X: 100000, Y: 500004}}}},
		},
	}
	polygons := FromExpanded(input)
	domain := rect(1, 5, 4, 5.00005).Scale(geom.I32Scale)
	report := AnalyzeScaled(polygons, domain, geom.I32Scale)
	// Below and Above tile [1,4]×[5,5.00003] along a slanted border that
	// only Above has vertices on. Short leaves a triangle under the
	// domain's top edge uncovered: 3° wide, 1e-5° tall.
	requireRegions(t, report, 1)
	gap := report.Regions[0]
	if gap.Layers != 0 || !near(gap.SquareDegrees, 1.5e-5) || len(gap.Zones) != 0 {
		t.Fatalf("unexpected region: %v", gap)
	}
	if gap.Min != [2]float64{1, 5.00004} || gap.Max != [2]float64{4, 5.00005} {
		t.Fatalf("bounds are not in degrees: %v", gap)
	}
	if gap.At[0] <= 1 || gap.At[0] >= 4 || gap.At[1] <= 5.00004 || gap.At[1] >= 5.00005 {
		t.Fatalf("point is not in degrees: %v", gap)
	}
	const degree = earthRadius * math.Pi / 180
	if want := 1.5e-5 * degree * degree * math.Cos(5.00004*math.Pi/180); math.Abs(gap.Area-want) > 1e-5*want {
		t.Fatalf("area = %v m², want about %v", gap.Area, want)
	}
}

func TestFromTimezones(t *testing.T) {
	ring := func(coords ...float32) []*pb.Point {
		var points []*pb.Point
		for i := 0; i < len(coords); i += 2 {
			points = append(points, &pb.Point{Lng: coords[i], Lat: coords[i+1]})
		}
		return points
	}
	input := &pb.Timezones{Timezones: []*pb.Timezone{
		{Name: "West", Polygons: []*pb.Polygon{{
			Points: ring(0, 0, 1, 0, 1, 1, 0, 1, 0, 0),
			Holes:  []*pb.Polygon{{Points: ring(0.25, 0.25, 0.25, 0.75, 0.75, 0.75, 0.75, 0.25, 0.25, 0.25)}},
		}}},
		{Name: "East", Polygons: []*pb.Polygon{{Points: ring(1, 0, 2, 0, 2, 1, 1, 1, 1, 0)}}},
	}}
	polygons := FromTimezones(input)
	if len(polygons) != 2 || polygons[0].Name != "West" || len(polygons[0].Holes) != 1 || len(polygons[1].Exterior) != 5 {
		t.Fatalf("unexpected polygons: %+v", polygons)
	}
	report := Analyze(polygons, rect(0, 0, 2, 1))
	requireRegions(t, report, 1)
	if r := report.Regions[0]; r.Layers != 0 || !near(r.SquareDegrees, 0.25) {
		t.Fatalf("unexpected region: %v", r)
	}
}
