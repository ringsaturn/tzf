package topology

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/ringsaturn/orb"
	"github.com/ringsaturn/orb/simplify"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
)

func gridOf(rings ...[][2]float32) *vertexGrid {
	data := make(map[ringRef]*ringData)
	for i, ring := range rings {
		data[ringRef{TimezoneIdx: i, HoleIdx: -1}] = &ringData{Points: lineToRing(ring)}
	}
	return newVertexGrid(data)
}

func TestVertexGrid(t *testing.T) {
	grid := gridOf(
		[][2]float32{{0, 0}, {1, 0}, {1, 1}, {0, 1}, {0, 0}},
		[][2]float32{{1, 0}, {2, 0}, {2, 1}, {1, 1}, {1, 0}},
		[][2]float32{{-180, -90}, {180, -90}, {180, 90}, {-180, 90}, {-180, -90}},
	)
	if got := len(grid.points); got != 10 {
		t.Fatalf("%d distinct vertices, want 10", got)
	}
	for _, tc := range []struct {
		lng, lat float32
		uses     int
	}{
		{0, 0, 1}, {1, 0, 2}, {1, 1, 2}, {2, 1, 1}, {-180, -90, 1}, {180, 90, 1}, {0.5, 0.5, 0},
	} {
		if got := grid.usesOf(&pb.Point{Lng: tc.lng, Lat: tc.lat}); got != tc.uses {
			t.Fatalf("usesOf(%v, %v) = %d, want %d", tc.lng, tc.lat, got, tc.uses)
		}
	}

	var found []orb.Point
	grid.search(0.5, -0.5, 2, 0.5, func(vertex orb.Point) bool {
		found = append(found, vertex)
		return true
	})
	slices.SortFunc(found, func(a, b orb.Point) int { return int(a[0] - b[0]) })
	if !slices.Equal(found, []orb.Point{{1, 0}, {2, 0}}) {
		t.Fatalf("search returned %v, want the two vertices in the box", found)
	}

	calls := 0
	grid.search(-180, -90, 180, 90, func(orb.Point) bool {
		calls++
		return calls < 3
	})
	if calls != 3 {
		t.Fatalf("search went on after fn returned false: %d calls", calls)
	}
}

func TestEnclosed(t *testing.T) {
	// A bay: the path dips south between (0,0) and (4,0).
	bay := []orb.Point{{0, 0}, {1, -1}, {3, -1}, {4, 0}}
	for _, tc := range []struct {
		name  string
		point orb.Point
		want  bool
	}{
		{"inside", orb.Point{2, -0.5}, true},
		{"outside, beyond the chord", orb.Point{2, 0.5}, false},
		{"outside, beyond the path", orb.Point{2, -1.5}, false},
		{"outside, beside", orb.Point{5, -0.5}, false},
		{"on the chord", orb.Point{2, 0}, true},
		{"on a slanted edge of the path", orb.Point{0.5, -0.5}, true},
		{"on the edge along the point's latitude", orb.Point{2, -1}, true},
		{"on the chord's line, past its end", orb.Point{5, 0}, false},
	} {
		if got := enclosed(bay, tc.point); got != tc.want {
			t.Fatalf("%s: enclosed = %v, want %v", tc.name, got, tc.want)
		}
	}

	// A path that crosses its own chord encloses a region on each side.
	zigzag := []orb.Point{{0, 0}, {1, 1}, {3, -1}, {4, 0}}
	if !enclosed(zigzag, orb.Point{1, 0.5}) || !enclosed(zigzag, orb.Point{3, -0.5}) {
		t.Fatal("regions on both sides of the chord must count")
	}
	if enclosed(zigzag, orb.Point{1, -0.5}) || enclosed(zigzag, orb.Point{3, 0.5}) {
		t.Fatal("points outside both regions reported enclosed")
	}

	// A closed path: its chord is a single point.
	loop := []orb.Point{{0, 0}, {2, 0}, {2, 2}, {0, 2}, {0, 0}}
	if !enclosed(loop, orb.Point{1, 1}) || enclosed(loop, orb.Point{3, 1}) {
		t.Fatal("closed path: inside and outside mixed up")
	}
}

// Without a vertex grid simplifyOpenPath must return exactly what the orb
// library does, so that the consistency test is the only thing that changes
// the output of the pipeline.
func TestSimplifyOpenPath_MatchesPlainDouglasPeucker(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for round := range 300 {
		n := 5 + rng.IntN(200)
		points := make([]*pb.Point, n)
		line := make(orb.LineString, n)
		lng, lat := float32(rng.Float64()*300-150), float32(rng.Float64()*120-60)
		for i := range points {
			lng += float32(rng.Float64()*0.004 - 0.001)
			lat += float32(rng.Float64()*0.004 - 0.002)
			if i > 0 && rng.IntN(10) == 0 {
				// repeated and collinear vertices
				lng, lat = points[i-1].Lng, points[i-1].Lat+0.001
			}
			points[i] = &pb.Point{Lng: lng, Lat: lat}
			line[i] = orb.Point{float64(lng), float64(lat)}
		}
		epsilon := 0.0002 + rng.Float64()*0.003
		want := simplify.DouglasPeucker(epsilon).Simplify(line.Clone()).(orb.LineString)
		got := simplifyOpenPath(points, epsilon, nil, nil)
		if len(got) != len(want) {
			t.Fatalf("round %d: %d points, orb keeps %d", round, len(got), len(want))
		}
		for i, point := range got {
			if float64(point.Lng) != want[i][0] || float64(point.Lat) != want[i][1] {
				t.Fatalf("round %d: point %d is %v, orb keeps %v", round, i, point, want[i])
			}
		}
	}
}

func TestSimplifyOpenPath_SplitsChordOverVertex(t *testing.T) {
	const epsilon = 0.005
	// A bay 0.004 deep: within epsilon of the chord from (0,0) to (1,0).
	path := lineToRing([][2]float32{{0, 0}, {0.2, -0.002}, {0.4, -0.004}, {0.6, -0.004}, {0.8, -0.002}, {1, 0}})

	t.Run("nothing in the bay", func(t *testing.T) {
		stats := &Stats{}
		got := simplifyOpenPath(path, epsilon, gridOf(), stats)
		if len(got) != 2 || stats.ChordsRejected != 0 {
			t.Fatalf("got %s, %d chords rejected; want the chord", formatRing(got), stats.ChordsRejected)
		}
	})
	t.Run("a vertex in the bay", func(t *testing.T) {
		stats := &Stats{}
		island := [][2]float32{{0.5, -0.002}, {0.52, -0.003}, {0.48, -0.003}, {0.5, -0.002}}
		got := simplifyOpenPath(path, epsilon, gridOf(island), stats)
		if stats.ChordsRejected == 0 {
			t.Fatalf("no chord rejected: %s", formatRing(got))
		}
		// The island was between the bay and the chord from (0,0) to (1,0)
		// and must still be between the simplified path and that chord.
		line := make([]orb.Point, len(got))
		for i, point := range got {
			line[i] = orb.Point{float64(point.Lng), float64(point.Lat)}
		}
		for _, vertex := range island {
			if !enclosed(line, orb.Point{float64(vertex[0]), float64(vertex[1])}) {
				t.Fatalf("island vertex %v is not between the simplified path %s and its chord any more", vertex, formatRing(got))
			}
		}
		if len(got) >= len(path) {
			t.Fatalf("path was not simplified at all: %s", formatRing(got))
		}
	})
	t.Run("a vertex beyond the bay", func(t *testing.T) {
		stats := &Stats{}
		got := simplifyOpenPath(path, epsilon, gridOf([][2]float32{{0.5, -0.0045}, {0.6, -0.1}, {0.4, -0.1}, {0.5, -0.0045}}), stats)
		if len(got) != 2 || stats.ChordsRejected != 0 {
			t.Fatalf("got %s, %d chords rejected; a vertex outside the bay must not matter", formatRing(got), stats.ChordsRejected)
		}
	})
	t.Run("the path's own vertices", func(t *testing.T) {
		stats := &Stats{}
		got := simplifyOpenPath(path, epsilon, gridOf(toCoords(path)), stats)
		if len(got) != 2 || stats.ChordsRejected != 0 {
			t.Fatalf("got %s, %d chords rejected; the path must not block itself", formatRing(got), stats.ChordsRejected)
		}
	})
}

func toCoords(points []*pb.Point) [][2]float32 {
	out := make([][2]float32, len(points))
	for i, point := range points {
		out[i] = [2]float32{point.Lng, point.Lat}
	}
	return out
}

// A ring whose own far side reaches into one of its bumps: a slit from the
// south ends just under a bump of the north edge. Flattening the bump would
// put the slit's tip outside the ring. Plain Douglas-Peucker does that and
// the self-intersection check restores the whole ring; the consistency test
// keeps the bump and nothing has to be restored.
func TestDo_RingDoesNotCrossItself(t *testing.T) {
	const epsilon = 0.005
	ring := [][2]float32{
		{0, 0}, {0.9, 0}, {1, 1.003}, {1.1, 0}, {2, 0},
		{2, 1}, {1.5, 1}, {1, 1.004}, {0.5, 1}, {0, 1},
	}
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "Slit", Polygons: []*pb.Polygon{{Points: lineToRing(ring)}}},
	}}

	_, _, plain := simplifyTimezones(input, epsilon, false)
	if plain.RingsFallbackOriginal != 1 {
		t.Fatalf("plain Douglas-Peucker restored %d rings, want 1: the test needs an input it folds", plain.RingsFallbackOriginal)
	}

	out, stats := DoWithStats(input, epsilon)
	if err := Validate(out); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	if stats.RingsFallbackOriginal != 0 || stats.ChordsRejected == 0 {
		t.Fatalf("fallback=%d chords_rejected=%d, want the bump kept by a rejected chord", stats.RingsFallbackOriginal, stats.ChordsRejected)
	}
	got := out.Timezones[0].Polygons[0].Points
	if !ringHasVertex(got, 1, 1.004) || !ringHasVertex(got, 1, 1.003) {
		t.Fatalf("bump or slit tip lost: %s", formatRing(got))
	}
	if ringHasVertex(got, 1.5, 1) && ringHasVertex(got, 0.5, 1) {
		t.Fatalf("nothing was simplified: %s", formatRing(got))
	}
}

// Two rings that meet in one point without sharing an edge: Wedge's tip is
// a vertex of Block's wavy east side, within epsilon of the chord along the
// side. Dropping it would leave the tip off Block's border. No edge is
// shared there and only two rings meet, but edges lead from the vertex to
// four others, which makes it a node.
func TestDo_TouchingVerticesStay(t *testing.T) {
	const epsilon = 0.005
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "Block", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{0, 0}, {1, 0}, {1.0005, 0.25}, {1.001, 0.5}, {1.0005, 0.75}, {1, 1}, {0, 1},
		})}}},
		{Name: "Wedge", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{1.001, 0.5}, {2, 0.4}, {2, 0.6},
		})}}},
	}}
	out, stats := DoWithStats(input, epsilon)
	if err := Validate(out); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	// The point of contact in both rings, and nothing left for
	// pinTouchingVertices.
	if stats.FixedVertices != 2 || stats.TouchVertices != 0 {
		t.Fatalf("FixedVertices = %d, TouchVertices = %d, want the point of contact fixed as a node in both rings", stats.FixedVertices, stats.TouchVertices)
	}
	block := ringByName(out, "Block")
	if !ringHasVertex(block, 1.001, 0.5) {
		t.Fatalf("Block lost the vertex Wedge touches it at: %s", formatRing(block))
	}
	if ringHasVertex(block, 1.0005, 0.25) || ringHasVertex(block, 1.0005, 0.75) {
		t.Fatalf("Block's side was not simplified around the contact: %s", formatRing(block))
	}
	requireSameFaces(t, input, out)
}

// A ring that runs out along a slit and back along the same edges. The
// slit's edges are used twice by one ring and are not shared; the vertex in
// the middle of the slit is no node, and the ring passes through it twice.
func TestPinTouchingVertices_RingAlongItsOwnEdge(t *testing.T) {
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "Slit", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{0, 0}, {2, 0}, {2, 1}, {1, 1}, {1, 0.6}, {1, 0.3}, {1, 0.6}, {1, 1}, {0, 1},
		})}}},
	}}
	rings := markRings(t, input)
	ring := rings[ringRef{TimezoneIdx: 0, PolygonIdx: 0, HoleIdx: -1}]
	before := len(ring.Fixed)
	pinned := pinTouchingVertices(rings, newVertexGrid(rings))
	if pinned != 2 || len(ring.Fixed) != before+2 {
		t.Fatalf("pinned = %d, fixed %d before and %d after, want both passes through the middle of the slit fixed", pinned, before, len(ring.Fixed))
	}
	for idx, point := range openRingView(ring.Points) {
		_, fixed := ring.Fixed[idx]
		if middle := point.Lng == 1 && point.Lat == 0.6; middle && !fixed {
			t.Fatalf("vertex %d in the middle of the slit is not fixed", idx)
		}
	}
}
