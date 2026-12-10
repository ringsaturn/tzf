package topology

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/ringsaturn/tzf/v2/internal/coverage"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
)

// requireSameFaces checks with the exact coverage analysis that
// simplification kept the source's faces: out has as many uncovered regions
// and as many multiply covered regions as the prepared source. A gap that
// opened, an overlap that closed or one that came apart changes a count.
func requireSameFaces(t *testing.T, input, out *pb.Timezones) {
	t.Helper()
	source := PrepareBaseline(input)
	domain := coverage.Rect{Min: [2]float64{math.Inf(1), math.Inf(1)}, Max: [2]float64{math.Inf(-1), math.Inf(-1)}}
	for _, polygon := range coverage.FromTimezones(source) {
		for _, p := range polygon.Exterior {
			domain.Min = [2]float64{min(domain.Min[0], p[0]-1), min(domain.Min[1], p[1]-1)}
			domain.Max = [2]float64{max(domain.Max[0], p[0]+1), max(domain.Max[1], p[1]+1)}
		}
	}
	before := coverage.Analyze(coverage.FromTimezones(source), domain)
	after := coverage.Analyze(coverage.FromTimezones(out), domain)
	if len(before.Gaps()) != len(after.Gaps()) || len(before.Overlaps()) != len(after.Overlaps()) {
		for _, region := range after.Regions {
			t.Log(region)
		}
		t.Fatalf("faces changed: %d gaps and %d overlaps in the source, %d and %d after simplification",
			len(before.Gaps()), len(before.Overlaps()), len(after.Gaps()), len(after.Overlaps()))
	}
}

func formatRing(ring []*pb.Point) string {
	var b strings.Builder
	for i, p := range ring {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "(%v,%v)", p.Lng, p.Lat)
	}
	return b.String()
}

func ringHasVertex(ring []*pb.Point, lng, lat float32) bool {
	want := newPointKey(&pb.Point{Lng: lng, Lat: lat})
	for _, p := range ring {
		if newPointKey(p) == want {
			return true
		}
	}
	return false
}

// tJunctionInput builds three zones around a T-junction: Land has one long
// edge on the meridian lng, and North and South meet on that edge at a vertex
// displaced east by off, which Land does not carry.
func tJunctionInput(lng, off float32) *pb.Timezones {
	return &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "Land", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{lng - 2, 10}, {lng, 10}, {lng, 12}, {lng - 2, 12},
		})}}},
		{Name: "North", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{lng + off, 11}, {lng + 2, 11}, {lng + 2, 12}, {lng, 12},
		})}}},
		{Name: "South", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{lng, 10}, {lng + 2, 10}, {lng + 2, 11}, {lng + off, 11},
		})}}},
	}}
}

// TestPrepareBaseline_SnapsTJunctionWithinFloat32Spacing pins the snap
// tolerance to the precision the coordinates are stored at. Upstream places a
// T-junction vertex on its neighbour's edge to within its own 1e-6 degree
// grid, but float32 storage moves every coordinate by up to half the float32
// spacing, which reaches 1.5e-5 degrees beyond 128 degrees of longitude. A
// fixed 1e-6 tolerance therefore leaves such junctions open: a sliver nobody
// covers when the vertex lands outside the edge, a sliver two zones cover when
// it lands inside.
func TestPrepareBaseline_SnapsTJunctionWithinFloat32Spacing(t *testing.T) {
	// 172.5 is exactly representable; the next float32 is 1.5e-5 further east.
	const lng = float32(172.5)
	next := math.Nextafter32(lng, 180)
	off := next - lng
	if off < 1e-5 {
		t.Fatalf("float32 spacing at %v = %v, test assumes about 1.5e-5", lng, off)
	}

	out := PrepareBaseline(tJunctionInput(lng, off))
	if !ringHasVertex(out.Timezones[0].Polygons[0].Points, next, 11) {
		t.Fatalf("Land did not receive the junction vertex one float32 step off its edge at %v", lng)
	}
	rings, edgeIndex := collectRings(out)
	markSharedEdges(rings, edgeIndex)
	for ref, ring := range rings {
		if out.Timezones[ref.TimezoneIdx].Name != "Land" {
			continue
		}
		shared := 0
		for _, e := range ring.Edges {
			if e.Shared {
				shared++
			}
		}
		if shared != 2 {
			t.Fatalf("Land shares %d edges with its neighbours after the snap, want 2", shared)
		}
	}

	// The same displacement where float32 is 30 times finer is a real
	// feature, not rounding, and must be left alone.
	const fine = float32(6.5)
	out = PrepareBaseline(tJunctionInput(fine, off))
	if ringHasVertex(out.Timezones[0].Polygons[0].Points, fine+off, 11) {
		t.Fatalf("Land was snapped to a vertex %v off its edge at %v, where float32 spacing is %v",
			off, fine, math.Nextafter32(fine, 180)-fine)
	}
}

// TestPrepareBaseline_NearDuplicateVerticesStayShared pins that removing a
// zero-length edge takes the same vertex out of every ring. Upstream borders
// carry vertices 1e-6 degrees apart; below 16 degrees float32 keeps them as
// two values less than 1e-6 apart, which samePoint treats as one point, so
// one of them has to go. Dropping the first of the pair in ring order made
// the two rings along a border, which run in opposite directions, drop
// different ones: the border was no longer shared and its two sides differed
// by up to 1e-6 degrees (2026f: the Slovenia–Croatia, Germany–Czechia and
// Netherlands–Belgium borders each had dozens of such places).
func TestPrepareBaseline_NearDuplicateVerticesStayShared(t *testing.T) {
	const lng = float32(15.030264)
	next := math.Nextafter32(lng, 180)
	if !samePoint(&pb.Point{Lng: lng, Lat: 45.5}, &pb.Point{Lng: next, Lat: 45.5}) {
		t.Fatalf("%v and %v are not the same point by samePoint; the test needs a pair that is", lng, next)
	}
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "West", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{15, 45}, {lng, 45.5}, {next, 45.5}, {15.06, 46}, {14, 46}, {14, 45},
		})}}},
		{Name: "East", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{15.06, 46}, {next, 45.5}, {lng, 45.5}, {15, 45}, {16, 45}, {16, 46},
		})}}},
	}}

	out := PrepareBaseline(input)
	rings, edgeIndex := collectRings(out)
	markSharedEdges(rings, edgeIndex)
	for ref, ring := range rings {
		name := out.Timezones[ref.TimezoneIdx].Name
		if n := len(ringUniquePoints(ring.Points)); n != 5 {
			t.Fatalf("%s has %d vertices after the zero-length edge was removed, want 5: %s", name, n, formatRing(ring.Points))
		}
		shared := 0
		for _, e := range ring.Edges {
			if e.Shared {
				shared++
			}
		}
		if shared != 2 {
			t.Fatalf("%s shares %d edges with its neighbour, want the 2 border edges: %s", name, shared, formatRing(ring.Points))
		}
	}
}

// TestDo_ThinOverlapKeepsCoverage is the regression for the lite gap on the
// Germany–Luxembourg border (2026f: the default finder returned no timezone
// at 6.130469,50.031568). The rivers there are a condominium, so upstream
// draws each country's border on the far bank and the two polygons overlap in
// a strip as wide as the river. Neither border is shared with anything, so
// each was simplified independently, and where the strip is narrower than
// epsilon the two simplified borders could end up on the wrong side of each
// other, which turns the overlap into a gap.
//
// Left reaches east to its border X, Right reaches west to its border Y, and
// X stays east of Y everywhere, so the strip between them belongs to both.
// Both borders bulge east at lat 2.5: X by slightly less than epsilon, Y by
// slightly more. Simplified independently, X collapses onto a straight line
// while Y keeps its bulge and ends up east of it. The consistency test
// rejects X's straight line because Y's vertices lie between it and X.
func TestDo_ThinOverlapKeepsCoverage(t *testing.T) {
	const (
		epsilon = 0.005
		d       = float32(0.0002)
	)
	left := [][2]float32{
		{-3, 1},
		{d, 1}, {d + 0.001, 1.5}, {d + 0.003, 2.0}, {d + 0.0048, 2.5}, {d + 0.003, 3.0}, {d + 0.001, 3.5}, {d, 4},
		{-3, 4},
		// A wavy free edge far from Right: no other vertex is near it and it
		// must still be simplified to a straight line.
		{-3, 3.9},
		{-2.999, 3.5}, {-2.998, 3.0}, {-2.999, 2.5}, {-2.998, 2.0}, {-2.999, 1.5},
		{-3, 1.1},
	}
	right := [][2]float32{
		{3, 1}, {3, 4},
		{-d, 4}, {-d + 0.001, 3.5}, {-d + 0.003, 3.0}, {-d + 0.0051, 2.5}, {-d + 0.003, 2.0}, {-d + 0.001, 1.5}, {-d, 1},
	}
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "Left", Polygons: []*pb.Polygon{{Points: lineToRing(left)}}},
		{Name: "Right", Polygons: []*pb.Polygon{{Points: lineToRing(right)}}},
	}}

	out, stats := DoWithStats(input, epsilon)
	if err := ValidateWithOptions(out, ReductionValidateOptions()); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}

	srcL, srcR := ringByName(input, "Left"), ringByName(input, "Right")
	outL, outR := ringByName(out, "Left"), ringByName(out, "Right")
	for lat := 1.025; lat < 4; lat += 0.05 {
		for lng := -0.004; lng < 0.012; lng += 0.0001 {
			x := lng + 0.00003
			if !pointInRing(x, lat, srcL) && !pointInRing(x, lat, srcR) {
				t.Fatalf("test input does not cover (%.5f,%.3f)", x, lat)
			}
			if !pointInRing(x, lat, outL) && !pointInRing(x, lat, outR) {
				t.Fatalf("coverage lost at (%.5f,%.3f): neither Left nor Right covers it after simplification", x, lat)
			}
		}
	}
	requireSameFaces(t, input, out)
	if stats.ChordsRejected == 0 {
		t.Fatalf("ChordsRejected = 0, want the chord across X's bulge rejected")
	}
	for _, p := range outL {
		if p.Lng > -2.9995 && p.Lng < -2.9 {
			t.Fatalf("free edge of Left kept its wave at %+v: a chord with no other vertex near it must be accepted", p)
		}
	}
	// X keeps only what the test asks for: fewer vertices than the source.
	if n, source := len(ringUniquePoints(outL)), len(ringUniquePoints(srcL)); n >= source-5 {
		t.Fatalf("Left has %d of its %d vertices left, want the wave gone", n, source)
	}
}

// TestDo_SharedBorderNextToOverlapKeepsCoverage covers the second way an
// overlap turns into a gap: a shared border that ends where the overlap
// begins. On the Germany–Luxembourg border the river condominium is
// interrupted by stretches of ordinary land border, which the two zones
// share. Simplifying such a shared chain moves it for both partners at once,
// and the part of the overlap that lies between the chain and its simplified
// version is removed from both (2026f: 6.198315,49.948495).
//
// West and East share the chain J-K-F-G-H. K is within epsilon of the chord
// J-F, so the chain is reduced to J-F-H. East's own border J-V leaves the
// junction J between the source chain and that chord, into West: west of it
// both zones cover the ground. The triangle J-K-F between the chain and the
// chord contains part of that overlap, and neither zone covers it afterwards.
//
// The chord also crosses East's border V-W, so East comes out self-
// intersecting. A ring of up to selfIntersectionMaxPoints points would be
// caught for that and restored, which hides the gap; country-sized rings are
// not checked. The zigzag along East's southern edge puts East in that class.
//
// The consistency test rejects the chord J-F: V lies between it and the
// chain.
func TestDo_SharedBorderNextToOverlapKeepsCoverage(t *testing.T) {
	const epsilon = 0.005
	west := [][2]float32{
		{0, 0}, {0.004, 0}, {0.004, 0.5}, {0.5, 0.5}, {1, 0.5},
		{1, 1}, {-1, 1}, {-1, -0.1},
	}
	east := [][2]float32{
		{1, 0.5}, {0.5, 0.5}, {0.004, 0.5}, {0.004, 0}, {0, 0},
		{0.002, 0.2}, {-0.3, 0.2}, {-0.3, -1},
	}
	east = append(east, coarseZigzag(-0.3, 1, -1)...)
	east = append(east, [2]float32{1, -1})
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "West", Polygons: []*pb.Polygon{{Points: lineToRing(west)}}},
		{Name: "East", Polygons: []*pb.Polygon{{Points: lineToRing(east)}}},
	}}

	out := Do(input, epsilon)
	if err := ValidateWithOptions(out, ReductionValidateOptions()); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}

	assertWestEastCoverage(t, input, out, 0.0125, 0.5, 0.025)
	requireSameFaces(t, input, out)
}

// TestDo_SharedBorderPassingOverlapKeepsCoverage is the same failure away
// from any junction, where West has no unshared border near enough to mark
// the overlap. East extends into West with a narrow triangle whose tip ends
// 0.001 degrees short of their shared border, inside a bump of that border.
// The bump is within epsilon of its chord and is removed, the triangle is
// kept, and its tip ends up east of the simplified border: West no longer
// covers it, and East's ring intersects itself there and does not contain it
// either. The consistency test rejects the chord across the bump because the
// triangle's tip lies between it and the bump.
func TestDo_SharedBorderPassingOverlapKeepsCoverage(t *testing.T) {
	const epsilon = 0.005
	west := [][2]float32{
		{0, 0}, {0, 0.1}, {0.004, 0.15}, {0.004, 0.25}, {0, 0.3}, {0, 0.5}, {0.5, 0.5}, {1, 0.5},
		{1, 1}, {-1, 1}, {-1, -0.1},
	}
	east := [][2]float32{
		{1, 0.5}, {0.5, 0.5}, {0, 0.5}, {0, 0.3}, {0.004, 0.25}, {0.004, 0.15}, {0, 0.1}, {0, 0},
		{-0.05, 0.05}, {-0.05, 0.19}, {0.003, 0.2}, {-0.05, 0.21}, {-0.3, 0.21}, {-0.3, -1},
	}
	east = append(east, coarseZigzag(-0.3, 1, -1)...)
	east = append(east, [2]float32{1, -1})
	input := &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "West", Polygons: []*pb.Polygon{{Points: lineToRing(west)}}},
		{Name: "East", Polygons: []*pb.Polygon{{Points: lineToRing(east)}}},
	}}

	out := Do(input, epsilon)
	if err := ValidateWithOptions(out, ReductionValidateOptions()); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	assertWestEastCoverage(t, input, out, 0.19955, 0.2005, 0.0001)
	requireSameFaces(t, input, out)
}

// coarseZigzag returns more than selfIntersectionMaxPoints vertices between
// lng from and to along lat, alternating 0.1 degrees south of it: far too
// coarse for the epsilons used here to remove any. A ring carrying it is not
// checked for self-intersection after simplification, like every country-
// sized ring in real data.
func coarseZigzag(from, to, lat float32) [][2]float32 {
	const teeth = selfIntersectionMaxPoints + 10
	out := make([][2]float32, 0, teeth)
	for i := 1; i <= teeth; i++ {
		out = append(out, [2]float32{from + (to-from)*float32(i)/(teeth+1), lat - 0.1*float32(i%2)})
	}
	return out
}

// assertWestEastCoverage samples lng -0.002..0.006 at the given latitudes and
// requires every sample to be covered by West or East after simplification.
// The input must cover all of them, some by both zones and some by one.
func assertWestEastCoverage(t *testing.T, input, out *pb.Timezones, latFrom, latTo, latStep float64) {
	t.Helper()
	srcW, srcE := ringByName(input, "West"), ringByName(input, "East")
	outW, outE := ringByName(out, "West"), ringByName(out, "East")
	if n := len(ringUniquePoints(outE)); n <= selfIntersectionMaxPoints {
		t.Fatalf("East has %d points after simplification, want more than %d so that it is not checked for self-intersection", n, selfIntersectionMaxPoints)
	}
	samples, overlap := 0, 0
	for lat := latFrom; lat < latTo; lat += latStep {
		for lng := -0.002; lng < 0.006; lng += 0.0001 {
			x := lng + 0.00003
			inW, inE := pointInRing(x, lat, srcW), pointInRing(x, lat, srcE)
			if !inW && !inE {
				t.Fatalf("test input does not cover (%.5f,%.5f)", x, lat)
			}
			samples++
			if inW && inE {
				overlap++
			}
			if !pointInRing(x, lat, outW) && !pointInRing(x, lat, outE) {
				t.Fatalf("coverage lost at (%.5f,%.5f): neither West nor East covers it after simplification", x, lat)
			}
		}
	}
	if overlap == 0 || overlap == samples {
		t.Fatalf("test input: %d of %d samples in the overlap, want some on both sides of East's border", overlap, samples)
	}
}

// A border that three rings follow: Inner lies inside Outer and both reach
// to the border with Neighbour between 0.2 and 0.8 of latitude, the way
// Asia/Urumqi lies inside Asia/Shanghai along the border with Kazakhstan.
// The vertices of that stretch are no nodes: every ring passes through them
// along the same two edges.
func borderOfThreeRings() *pb.Timezones {
	return &pb.Timezones{Version: "t", Timezones: []*pb.Timezone{
		{Name: "Neighbour", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{-1, 0}, {0, 0}, {0.0005, 0.1}, {0.001, 0.2}, {0.0015, 0.35}, {0.001, 0.5},
			{0.0015, 0.65}, {0.001, 0.8}, {0.0005, 0.9}, {0, 1}, {-1, 1},
		})}}},
		{Name: "Outer", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{0, 0}, {2, 0}, {2, 1}, {0, 1}, {0.0005, 0.9}, {0.001, 0.8}, {0.0015, 0.65},
			{0.001, 0.5}, {0.0015, 0.35}, {0.001, 0.2}, {0.0005, 0.1},
		})}}},
		{Name: "Inner", Polygons: []*pb.Polygon{{Points: lineToRing([][2]float32{
			{0.001, 0.8}, {0.0015, 0.65}, {0.001, 0.5}, {0.0015, 0.35}, {0.001, 0.2},
			{1, 0.2}, {1, 0.8},
		})}}},
	}}
}

func TestDo_BorderOfThreeRingsIsSimplifiedOnce(t *testing.T) {
	input := borderOfThreeRings()
	out, stats := DoWithStats(input, 0.005)
	if err := ValidateWithOptions(out, ReductionValidateOptions()); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	for _, name := range []string{"Neighbour", "Outer", "Inner"} {
		ring := ringByName(out, name)
		if !ringHasVertex(ring, 0.001, 0.2) || !ringHasVertex(ring, 0.001, 0.8) {
			t.Fatalf("%s lost a node of the border: %s", name, formatRing(ring))
		}
		for _, lat := range []float32{0.35, 0.5, 0.65} {
			if ringHasVertex(ring, 0.0015, lat) || ringHasVertex(ring, 0.001, lat) {
				t.Fatalf("%s kept the vertex at latitude %v of a border within epsilon of its chord: %s", name, lat, formatRing(ring))
			}
		}
	}
	// The nodes at 0.2 and 0.8 in three rings each, and the two ends of the
	// border in two.
	if stats.FixedVertices != 10 {
		t.Fatalf("FixedVertices = %d, want 10", stats.FixedVertices)
	}
	requireSameFaces(t, input, out)
}

func TestBuildTopoTimezones_BorderOfThreeRingsStoredOnce(t *testing.T) {
	input := borderOfThreeRings()
	topo := BuildTopoTimezones(input)
	references := make(map[int32]int)
	for _, tz := range topo.Timezones {
		for _, polygon := range tz.Polygons {
			for _, segment := range polygon.Exterior {
				switch content := segment.Content.(type) {
				case *pb.RingSegment_EdgeForward:
					references[content.EdgeForward]++
				case *pb.RingSegment_EdgeReversed:
					references[content.EdgeReversed]++
				}
			}
		}
	}
	var three []*pb.SharedEdge
	for id, n := range references {
		if n == 3 {
			three = append(three, topo.SharedEdges[id])
		}
	}
	if len(three) != 1 || len(three[0].Points) != 5 {
		t.Fatalf("references per shared edge = %v, want one edge of five points used by three rings", references)
	}
	decoded := DecodeTopoTimezones(topo)
	for i, tz := range PrepareBaseline(input).Timezones {
		want, got := toCoords(tz.Polygons[0].Points), toCoords(decoded.Timezones[i].Polygons[0].Points)
		if len(want) != len(got) {
			t.Fatalf("%s: %d points decoded, want %d", tz.Name, len(got), len(want))
		}
	}
}
