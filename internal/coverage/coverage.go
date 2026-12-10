// Package coverage measures how a set of polygons covers the plane. The
// timezone polygons are meant to tile the world: every point belongs to one
// polygon, apart from the areas upstream lists as intentional overlaps. This
// package finds the places where that does not hold, each as a polygon with
// its area:
//
//   - gaps, the regions no polygon covers: the connected pieces of the
//     domain minus the union of the polygons;
//   - overlaps, the regions several polygons cover: the connected pieces of
//     the intersection of the polygons each one names.
//
// The result is computed from the polygon edges; it does not sample, and it
// has no tolerance. A gap of any size is found, including the slivers of a
// few square metres that a border leaves when its two sides do not use the
// same vertices. Every decision is made on the exact coordinates. float64
// rounding enters in two places, both after the decisions: the reported
// areas, and the vertices of a region that are points where two input edges
// cross.
//
// # Method
//
// Every ring is read with its polygon on the left: exteriors counter-
// clockwise, holes clockwise, whatever the input winding. The number of
// polygons covering a point then changes by one across every ring edge, up
// on the left and down on the right. An edge two rings traverse in opposite
// directions is a border with one polygon on each side: the count is the
// same on both sides and the pair cancels. In a tiling without gaps or
// overlaps every edge cancels. The edges that remain bound exactly the
// regions where the count is not one. They are a small part of the input:
// 1.3% of the 8.3 million edges of the full TBB 2026f data, 1.4% of the
// 0.96 million edges of the simplified data.
//
// The remaining edges are cut where they cross and where an end of one lies
// inside another, so that the pieces meet only at their ends (subdivide).
// The point where two edges cross has rational coordinates, and it keeps
// them: rounding it would move it off both edges, and a piece that ends at a
// moved point can cross edges the original did not. Pieces that coincide
// cancel in the same way as whole edges. The pieces form a planar graph
// whose faces each have one cover count, and tracing the boundaries of the
// faces in the graph gives the rings of every region (newGraph, graph.ring).
//
// The counts come from a sweep over the vertical slabs between the
// longitudes of the vertices (graph.sweep). Inside a slab the pieces do not
// meet, so they have one order from bottom to top, and adding up their
// weights in that order gives the count between each pair of neighbours.
// The same pass sums the areas and joins the outer boundary of a face with
// the boundaries of the islands in it. float64 orders two pieces when they
// are further apart than its error; rational arithmetic orders the rest.
//
// A face has one cover count, but not always one set of polygons: where A
// lies over the border between B and C, both sides are covered twice, and
// the border cancelled. For the faces several polygons cover, the borders
// inside are put back and the face is divided along them
// (graph.splitOverlaps), so that every overlap is the intersection of the
// polygons it names.
//
// # Counting and ray casting
//
// The count is the sum of oriented ring areas, which is what the finder's
// even-odd ray casting returns as long as no ring crosses itself and holes
// stay inside their exterior. Where a ring does cross itself the two can
// differ: ray casting may report more polygons than the count. They cannot
// differ the other way in a way that hides a gap: if the count is one
// everywhere and holes are nested, an odd number of rings winds around every
// point, so ray casting finds at least one polygon there. Region.Zones is
// obtained by ray casting at Region.At, with the finder's own geometry code,
// and shows what a query at that point returns.
package coverage

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/ringsaturn/tzf/v2/internal/embedbin"
	"github.com/ringsaturn/tzf/v2/internal/geom"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
)

// Outside is the name reported for the area beyond the domain, which counts
// as covered. A polygon reaching past the domain overlaps it.
const Outside = "(outside)"

// earthRadius is the mean radius used to convert areas to square metres.
const earthRadius = 6371008.8

// orderFilter is the difference in latitude, in degrees, above which
// float64 is trusted to order two edges at a given longitude. Evaluating an
// edge at a float64 longitude is off by less than 2e-13 degrees for
// coordinates within ±360. Scaled coordinates scale the error and the filter
// with them. Where the longitude or an end of the edge is a rounded
// crossing, the sweep adds the error that brings, which grows with the
// slope of the edge (sweepEdge.slack).
const orderFilter = 1e-11

// atLng and atLat place a region's reported point inside one of its parts,
// as fractions of the part's width and height. The fractions are irrational
// (√2-1 and √6-2) so that the point does not land on a border that runs
// through the region at a round coordinate, such as a meridian: on a border
// ray casting names the polygons of both sides.
const (
	atLng = 0.41421356237309515
	atLat = 0.44948974278317788
)

// Polygon is one named polygon in degrees: an exterior ring and its holes.
// Rings may be open or closed and wound either way.
type Polygon struct {
	Name     string
	Exterior [][2]float64
	Holes    [][][2]float64
}

// Rect is an axis-aligned rectangle in degrees.
type Rect struct {
	Min, Max [2]float64
}

// World is the lng/lat rectangle the timezone polygons tile.
var World = Rect{Min: [2]float64{-180, -90}, Max: [2]float64{180, 90}}

// Scale returns the rectangle with its coordinates multiplied by factor.
func (r Rect) Scale(factor float64) Rect {
	return Rect{
		Min: [2]float64{r.Min[0] * factor, r.Min[1] * factor},
		Max: [2]float64{r.Max[0] * factor, r.Max[1] * factor},
	}
}

// Region is a connected part of the plane covered by a number of polygons
// other than one.
type Region struct {
	// Layers is the number of polygons covering the region: 0 for a gap, 2
	// or more for an overlap. The area outside the domain counts as one.
	Layers int
	// Area is the region's area on the sphere in square metres.
	Area float64
	// SquareDegrees is the region's area in the lng/lat plane.
	SquareDegrees float64
	// Exterior is the region's outer boundary, counter-clockwise and closed:
	// its first point is repeated at the end. Its vertices are the corners
	// of the region. A corner is a vertex of an input ring, or the point
	// where two input edges cross, rounded to float64. A region thinner than
	// float64 resolves is still reported, with its area, and its rounded
	// ring can then enclose nothing.
	Exterior [][2]float64
	// Holes are the boundaries of the areas inside Exterior that are not
	// part of the region, clockwise and closed.
	Holes [][][2]float64
	// Min and Max bound the region.
	Min, Max [2]float64
	// At is a point inside the region.
	At [2]float64
	// Zones names the polygons that contain At by ray casting, one entry per
	// polygon, in input order. Outside is added when At is beyond the domain.
	Zones []string
}

// Report is the result of Analyze.
type Report struct {
	// Edges is the number of ring edges read.
	Edges int
	// Unpaired is the number of distinct edges left after cancelling the
	// ones two rings traverse in opposite directions.
	Unpaired int
	// Regions lists every region whose Layers is not one, largest first.
	Regions []Region
}

// Gaps returns the regions no polygon covers.
func (r *Report) Gaps() []Region {
	return r.filter(func(layers int) bool { return layers == 0 })
}

// Overlaps returns the regions more than one polygon covers.
func (r *Report) Overlaps() []Region {
	return r.filter(func(layers int) bool { return layers > 1 })
}

func (r *Report) filter(keep func(layers int) bool) []Region {
	var out []Region
	for _, region := range r.Regions {
		if keep(region.Layers) {
			out = append(out, region)
		}
	}
	return out
}

// TotalArea returns the summed area of regions in square metres.
func TotalArea(regions []Region) float64 {
	total := 0.0
	for _, region := range regions {
		total += region.Area
	}
	return total
}

// String summarises the report in one line.
func (r *Report) String() string {
	gaps, overlaps := r.Gaps(), r.Overlaps()
	return fmt.Sprintf(
		"coverage: edges=%d unpaired=%d gaps=%d (%.6g m²) overlaps=%d (%.6g m²)",
		r.Edges, r.Unpaired, len(gaps), TotalArea(gaps), len(overlaps), TotalArea(overlaps),
	)
}

// String formats the region on one line.
func (r Region) String() string {
	return fmt.Sprintf(
		"layers=%d area=%.6g m² at (%.7f, %.7f) bounds [%.6f, %.6f]–[%.6f, %.6f] zones=[%s]",
		r.Layers, r.Area, r.At[0], r.At[1], r.Min[0], r.Min[1], r.Max[0], r.Max[1], strings.Join(r.Zones, " "),
	)
}

// FromTimezones converts the pipeline model into the polygons Analyze takes.
func FromTimezones(input *pb.Timezones) []Polygon {
	ring := func(points []*pb.Point) [][2]float64 {
		out := make([][2]float64, len(points))
		for i, point := range points {
			out[i] = [2]float64{float64(point.Lng), float64(point.Lat)}
		}
		return out
	}
	var polygons []Polygon
	for _, tz := range input.Timezones {
		for _, poly := range tz.Polygons {
			polygon := Polygon{Name: tz.Name, Exterior: ring(poly.Points)}
			for _, hole := range poly.Holes {
				polygon.Holes = append(polygon.Holes, ring(hole.Points))
			}
			polygons = append(polygons, polygon)
		}
	}
	return polygons
}

// FromExpanded converts the polygons of a decoded .tzb into the polygons
// AnalyzeScaled takes. The coordinates stay the file's integers, degrees
// times geom.I32Scale, so the analysis runs on exactly the geometry the
// finders query.
func FromExpanded(input *embedbin.Expanded) []Polygon {
	ring := func(points []geom.I32Point) [][2]float64 {
		out := make([][2]float64, len(points))
		for i, point := range points {
			out[i] = [2]float64{float64(point.X), float64(point.Y)}
		}
		return out
	}
	var polygons []Polygon
	for i, name := range input.Names {
		for _, poly := range input.Polygons[i] {
			polygon := Polygon{Name: name, Exterior: ring(poly.Exterior)}
			for _, hole := range poly.Holes {
				polygon.Holes = append(polygon.Holes, ring(hole))
			}
			polygons = append(polygons, polygon)
		}
	}
	return polygons
}

// Analyze reports the regions of domain covered by no polygon or by several.
// The area outside domain counts as covered once, so a gap that touches the
// domain's border is bounded and reported, and so is a polygon that reaches
// past it.
func Analyze(polygons []Polygon, domain Rect) *Report {
	return AnalyzeScaled(polygons, domain, 1)
}

// AnalyzeScaled is Analyze for polygons and a domain whose coordinates are
// degrees multiplied by scale, such as the integers of a .tzb. The analysis
// runs on the coordinates as given; the report is in degrees.
func AnalyzeScaled(polygons []Polygon, domain Rect, scale float64) *Report {
	report := &Report{}

	net := make(map[edge]load)
	report.Edges = polygonEdges(polygons, func(a, b point) {
		addEdge(net, a, b, 1)
	})
	report.Unpaired = len(net)

	// The outside is a polygon with the domain as its hole, which runs
	// clockwise: along the bottom to the left, up, along the top, down.
	corners := [4]point{
		{domain.Max[0], domain.Min[1]},
		{domain.Min[0], domain.Min[1]},
		{domain.Min[0], domain.Max[1]},
		{domain.Max[0], domain.Max[1]},
	}
	for i, corner := range corners {
		if next := corners[(i+1)%len(corners)]; next != corner {
			addEdge(net, corner, next, 1)
		}
	}
	source := make(map[edge]load, len(net))
	for e, l := range net {
		source[e] = l
	}

	locate := newLocator(polygons)
	g, parts := arrange(net, scale)
	if split := g.splitOverlaps(parts, source, polygons, locate, scale); split != nil {
		g = newGraph(split)
		parts = g.sweep(1, scale)
	}
	report.Regions = g.regions(parts, locate, domain, scale)
	return report
}

// regions turns the faces whose cover count is not one into the report's
// regions and names the polygons found at each.
func (g *graph) regions(parts []part, locate *locator, domain Rect, scale float64) []Region {
	type shape struct {
		exterior [][2]float64
		holes    [][][2]float64
		min, max point
	}
	shapes := make(map[int32]*shape)
	closed := func(ring []point) [][2]float64 {
		out := make([][2]float64, 0, len(ring)+1)
		for _, p := range ring {
			out = append(out, [2]float64{p[0] / scale, p[1] / scale})
		}
		return append(out, out[0])
	}
	for c := range g.first {
		if g.count[c] == 1 {
			continue
		}
		root := g.find(int32(c))
		s := shapes[root]
		if s == nil {
			s = &shape{}
			shapes[root] = s
		}
		ring, sign := g.ring(int32(c))
		if sign <= 0 {
			// An island thinner than float64 resolves leaves no hole.
			if len(ring) >= 3 {
				s.holes = append(s.holes, closed(ring))
			}
			continue
		}
		if s.exterior != nil {
			panic("coverage: a face has two outer boundaries")
		}
		s.exterior = closed(ring)
		s.min, s.max = ring[0], ring[0]
		for _, p := range ring {
			s.min = point{min(s.min[0], p[0]), min(s.min[1], p[1])}
			s.max = point{max(s.max[0], p[0]), max(s.max[1], p[1])}
		}
	}

	var out []Region
	for root, f := range g.faces(parts) {
		s := shapes[root]
		if s == nil || s.exterior == nil {
			panic("coverage: a face has no outer boundary")
		}
		if f.area <= 0 {
			continue
		}
		slices.SortFunc(s.holes, func(a, b [][2]float64) int {
			return cmp.Or(cmp.Compare(a[0][0], b[0][0]), cmp.Compare(a[0][1], b[0][1]))
		})
		region := Region{
			Layers:        int(g.count[root]),
			Area:          f.area,
			SquareDegrees: f.degrees,
			Exterior:      s.exterior,
			Holes:         s.holes,
			Min:           [2]float64{s.min[0] / scale, s.min[1] / scale},
			Max:           [2]float64{s.max[0] / scale, s.max[1] / scale},
			At:            [2]float64{f.at[0] / scale, f.at[1] / scale},
			Zones:         locate.zones(f.at),
		}
		if f.at[0] < domain.Min[0] || f.at[0] > domain.Max[0] || f.at[1] < domain.Min[1] || f.at[1] > domain.Max[1] {
			region.Zones = append(region.Zones, Outside)
		}
		out = append(out, region)
	}
	slices.SortFunc(out, func(a, b Region) int {
		return cmp.Or(cmp.Compare(b.Area, a.Area), cmp.Compare(a.At[0], b.At[0]), cmp.Compare(a.At[1], b.At[1]), cmp.Compare(a.Layers, b.Layers))
	})
	return out
}

// locator answers which polygons contain a point, with the geometry code
// the finder uses. Polygons are indexed on first use.
type locator struct {
	polygons []Polygon
	bounds   []Rect
	built    []*geom.Polygon
}

func newLocator(polygons []Polygon) *locator {
	l := &locator{
		polygons: polygons,
		bounds:   make([]Rect, len(polygons)),
		built:    make([]*geom.Polygon, len(polygons)),
	}
	for i, polygon := range polygons {
		b := Rect{
			Min: [2]float64{math.Inf(1), math.Inf(1)},
			Max: [2]float64{math.Inf(-1), math.Inf(-1)},
		}
		for _, p := range polygon.Exterior {
			b.Min = [2]float64{min(b.Min[0], p[0]), min(b.Min[1], p[1])}
			b.Max = [2]float64{max(b.Max[0], p[0]), max(b.Max[1], p[1])}
		}
		l.bounds[i] = b
	}
	return l
}

func (l *locator) zones(at [2]float64) []string {
	var names []string
	for i, b := range l.bounds {
		if at[0] < b.Min[0] || at[0] > b.Max[0] || at[1] < b.Min[1] || at[1] > b.Max[1] {
			continue
		}
		if l.built[i] == nil {
			ring := func(points [][2]float64) []geom.Point {
				out := make([]geom.Point, len(points))
				for j, p := range points {
					out[j] = geom.Point{X: p[0], Y: p[1]}
				}
				return out
			}
			holes := make([][]geom.Point, len(l.polygons[i].Holes))
			for j, hole := range l.polygons[i].Holes {
				holes[j] = ring(hole)
			}
			l.built[i] = geom.NewPolygon(ring(l.polygons[i].Exterior), holes)
		}
		if l.built[i].ContainsPointAllowOnEdge(geom.Point{X: at[0], Y: at[1]}) {
			names = append(names, l.polygons[i].Name)
		}
	}
	return names
}
