// Package coverage measures how a set of polygons covers the plane. The
// timezone polygons are meant to tile the world: every point belongs to one
// polygon, apart from the areas upstream lists as intentional overlaps. This
// package finds the places where that does not hold: the regions no polygon
// covers (gaps) and the regions more than one polygon covers (overlaps),
// each with its area, its position and the polygons found there.
//
// The result is computed from the polygon edges and is exact up to float64
// rounding of the reported areas; it does not sample. A gap of any size is
// found, including the slivers of a few square metres that a border leaves
// when its two sides do not use the same vertices.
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
// 1.3% of the 8.3 million edges of the full TBB 2026f data, 6% of the 1.1
// million edges of the simplified data.
//
// The remaining edges are cut into vertical slabs at every endpoint and
// every crossing. Inside a slab the edges do not meet, so they have one
// order from bottom to top, and adding up their contributions in that order
// gives the count between each pair of neighbours. Neighbouring pieces with
// the same count are joined into regions across slab boundaries.
//
// The order inside a slab is decided at the slab's middle with exact
// rational arithmetic whenever float64 cannot tell two edges apart, so edges
// that lie on one line are recognised as such and a gap is not reported as
// an overlap or the reverse.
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
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/ringsaturn/tzf/v2/internal/embedbin"
	"github.com/ringsaturn/tzf/v2/internal/geom"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
	"github.com/ringsaturn/tzf/v2/internal/robust"
	"github.com/tidwall/rtree"
)

// Outside is the name reported for the area beyond the domain, which counts
// as covered. A polygon reaching past the domain overlaps it.
const Outside = "(outside)"

// earthRadius is the mean radius used to convert areas to square metres.
const earthRadius = 6371008.8

// orderFilter is the difference in latitude above which float64 is trusted
// to order two edges at a given longitude. Evaluating an edge at a longitude
// is off by less than 2e-13 degrees for coordinates within ±360.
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

	net := make(map[edge]int32)
	for _, polygon := range polygons {
		report.Edges += addRing(net, polygon.Exterior, false)
		for _, hole := range polygon.Holes {
			report.Edges += addRing(net, hole, true)
		}
	}
	report.Unpaired = len(net)

	// The outside is a polygon with the domain as its hole. Only the hole's
	// bottom and top matter: vertical edges have no width for the sweep.
	addEdge(net, [2]float64{domain.Max[0], domain.Min[1]}, [2]float64{domain.Min[0], domain.Min[1]}, 1)
	addEdge(net, [2]float64{domain.Min[0], domain.Max[1]}, [2]float64{domain.Max[0], domain.Max[1]}, 1)

	segments := make([]segment, 0, len(net))
	for e, w := range net {
		if e.ax == e.bx {
			continue
		}
		// edge runs left to right; a positive net weight has the polygon on
		// its left, which is above.
		segments = append(segments, segment{lx: e.ax, ly: e.ay, rx: e.bx, ry: e.by, up: w})
	}
	slices.SortFunc(segments, func(a, b segment) int {
		for _, d := range [...]float64{a.lx - b.lx, a.ly - b.ly, a.rx - b.rx, a.ry - b.ry} {
			switch {
			case d < 0:
				return -1
			case d > 0:
				return 1
			}
		}
		return 0
	})

	parts := sweep(segments, eventLongitudes(segments), scale)
	report.Regions = regions(parts, polygons, domain, scale)
	return report
}

// edge is an undirected ring edge, stored from its smaller endpoint (by
// longitude, then latitude) to its larger one.
type edge struct {
	ax, ay, bx, by float64
}

// addRing adds the edges of one ring to net, each with the weight +1 in the
// direction that has the polygon on its left, and returns the number added.
func addRing(net map[edge]int32, ring [][2]float64, hole bool) int {
	if n := len(ring); n > 1 && ring[0] == ring[n-1] {
		ring = ring[:n-1]
	}
	if len(ring) < 3 {
		return 0
	}
	area := 0.0
	for i, p := range ring {
		q := ring[(i+1)%len(ring)]
		area += float64(p[0]*q[1]) - float64(q[0]*p[1])
	}
	// The polygon is on the left of a counter-clockwise exterior and of a
	// clockwise hole.
	forward := (area >= 0) != hole
	added := 0
	for i, p := range ring {
		q := ring[(i+1)%len(ring)]
		if p == q {
			continue
		}
		if forward {
			addEdge(net, p, q, 1)
		} else {
			addEdge(net, q, p, 1)
		}
		added++
	}
	return added
}

// addEdge adds weight to the directed edge a→b. Opposite directions cancel
// and an edge whose weight returns to zero leaves the map.
func addEdge(net map[edge]int32, a, b [2]float64, weight int32) {
	key := edge{ax: a[0], ay: a[1], bx: b[0], by: b[1]}
	if a[0] > b[0] || (a[0] == b[0] && a[1] > b[1]) {
		key = edge{ax: b[0], ay: b[1], bx: a[0], by: a[1]}
		weight = -weight
	}
	if w := net[key] + weight; w == 0 {
		delete(net, key)
	} else {
		net[key] = w
	}
}

// segment is a non-vertical unpaired edge from its left end to its right
// end. up is the change in the number of covering polygons when the segment
// is crossed upwards.
type segment struct {
	lx, ly, rx, ry float64
	up             int32
	// y is the latitude at the middle of the current slab.
	y float64
}

// at returns the segment's latitude at longitude x within its range.
func (s *segment) at(x float64) float64 {
	switch {
	case x <= s.lx:
		return s.ly
	case x >= s.rx:
		return s.ry
	}
	return s.ly + (s.ry-s.ly)*((x-s.lx)/(s.rx-s.lx))
}

// eventLongitudes returns, in increasing order, every longitude at which the
// bottom-to-top order of the segments can change: their endpoints and the
// points where two of them cross.
func eventLongitudes(segments []segment) []float64 {
	xs := make([]float64, 0, 2*len(segments))
	var tree rtree.RTreeG[int]
	for i := range segments {
		s := &segments[i]
		xs = append(xs, s.lx, s.rx)
		tree.Insert([2]float64{s.lx, min(s.ly, s.ry)}, [2]float64{s.rx, max(s.ly, s.ry)}, i)
	}
	for i := range segments {
		s := &segments[i]
		a1, a2 := [2]float64{s.lx, s.ly}, [2]float64{s.rx, s.ry}
		tree.Search([2]float64{s.lx, min(s.ly, s.ry)}, [2]float64{s.rx, max(s.ly, s.ry)}, func(_, _ [2]float64, j int) bool {
			if j <= i {
				return true
			}
			t := &segments[j]
			b1, b2 := [2]float64{t.lx, t.ly}, [2]float64{t.rx, t.ry}
			// Segments that touch, share an end or lie on one line do not
			// change order anywhere but at an endpoint.
			if robust.Orient(a1, a2, b1)*robust.Orient(a1, a2, b2) >= 0 || robust.Orient(b1, b2, a1)*robust.Orient(b1, b2, a2) >= 0 {
				return true
			}
			x := crossingLongitude(a1, a2, b1, b2)
			xs = append(xs, min(max(x, s.lx, t.lx), s.rx, t.rx))
			return true
		})
	}
	slices.Sort(xs)
	return slices.Compact(xs)
}

// part is the piece of a region inside one slab: the area between two
// segments that are neighbours there. Areas are in square metres and square
// degrees, positions in the coordinates of the input.
type part struct {
	layers        int32
	area, degrees float64
	min, max      [2]float64
	at            [2]float64
	height        float64
}

// span is the latitude range a part occupies on one side of its slab.
type span struct {
	lo, hi float64
	id     int32
	layers int32
}

// sweep walks the slabs between consecutive event longitudes and returns the
// parts whose cover count is not one, merged into regions: parts[i].layers
// is zero for every part that was merged into another.
func sweep(segments []segment, xs []float64, scale float64) []part {
	var (
		parts  []part
		parent []int32
		active []*segment
		// left and right hold the spans of the current slab on its two
		// sides, previous the right side of the slab before it.
		left, right, previous []span
		next                  int
	)
	find := func(i int32) int32 {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}

	for i := 0; i+1 < len(xs); i++ {
		xl, xr := xs[i], xs[i+1]
		kept := active[:0]
		for _, s := range active {
			if s.rx > xl {
				kept = append(kept, s)
			}
		}
		active = kept
		for next < len(segments) && segments[next].lx <= xl {
			active = append(active, &segments[next])
			next++
		}
		xm := xl + (xr-xl)/2
		if xm <= xl || xm >= xr {
			// The slab is narrower than float64 can split.
			continue
		}
		for _, s := range active {
			s.y = s.at(xm)
		}
		// The order of the previous slab is nearly the order of this one,
		// which is the case insertion sort is linear for.
		for a := 1; a < len(active); a++ {
			s := active[a]
			b := a
			for b > 0 && compareAt(active[b-1], s, xm) > 0 {
				active[b] = active[b-1]
				b--
			}
			active[b] = s
		}

		left, right = left[:0], right[:0]
		layers := int32(1)
		for a := 0; a < len(active); {
			// Segments on one line are crossed together.
			lower := active[a]
			layers += lower.up
			for a++; a < len(active) && compareAt(lower, active[a], xm) == 0; a++ {
				layers += active[a].up
			}
			if a == len(active) || layers == 1 {
				continue
			}
			upper := active[a]
			lo := [3]float64{lower.at(xl), lower.y, lower.at(xr)}
			hi := [3]float64{upper.at(xl), upper.y, upper.at(xr)}
			heights := [3]float64{max(hi[0]-lo[0], 0), max(hi[1]-lo[1], 0), max(hi[2]-lo[2], 0)}
			if heights[0] == 0 && heights[1] == 0 && heights[2] == 0 {
				continue
			}
			at := [2]float64{xm, lo[1] + heights[1]/2}
			if x := xl + atLng*(xr-xl); x > xl && x < xr {
				if bottom, top := lower.at(x), upper.at(x); top > bottom {
					if y := bottom + atLat*(top-bottom); y > bottom && y < top {
						at = [2]float64{x, y}
					}
				}
			}
			id := int32(len(parts))
			parts = append(parts, part{
				layers:  layers,
				area:    sphereArea(xl/scale, xr/scale, lo, hi, scale),
				degrees: (heights[0] + heights[2]) / 2 * (xr - xl) / (scale * scale),
				min:     [2]float64{xl, min(lo[0], lo[2])},
				max:     [2]float64{xr, max(hi[0], hi[2])},
				at:      at,
				height:  heights[1],
			})
			parent = append(parent, id)
			left = append(left, span{lo: lo[0], hi: hi[0], id: id, layers: layers})
			right = append(right, span{lo: lo[2], hi: hi[2], id: id, layers: layers})
		}

		// Parts of neighbouring slabs belong to one region when they have
		// the same count and share a stretch of the boundary between them.
		// A vertical edge cannot separate them there: it would make the
		// counts differ.
		for a, b := 0, 0; a < len(previous) && b < len(left); {
			p, c := previous[a], left[b]
			if p.layers == c.layers && min(p.hi, c.hi) > max(p.lo, c.lo) {
				if rp, rc := find(p.id), find(c.id); rp != rc {
					parent[rc] = rp
				}
			}
			if p.hi < c.hi {
				a++
			} else {
				b++
			}
		}
		previous = append(previous[:0], right...)
	}

	for i := range parts {
		root := find(int32(i))
		if root == int32(i) {
			continue
		}
		into, from := &parts[root], &parts[i]
		into.area += from.area
		into.degrees += from.degrees
		into.min = [2]float64{min(into.min[0], from.min[0]), min(into.min[1], from.min[1])}
		into.max = [2]float64{max(into.max[0], from.max[0]), max(into.max[1], from.max[1])}
		// The reported point is taken from the tallest part.
		if from.height > into.height {
			into.at, into.height = from.at, from.height
		}
		from.layers = 1
	}
	return parts
}

// sphereArea returns the area in square metres between two segments over the
// slab from longitude xl to xr in degrees, given their latitudes, in degrees
// times scale, at the slab's left side, middle and right side. Longitude and
// latitude are taken as plane coordinates for the shape and the sphere for
// the measure, integrated with Simpson's rule.
func sphereArea(xl, xr float64, lo, hi [3]float64, scale float64) float64 {
	const rad = math.Pi / 180
	strip := func(i int) float64 {
		if hi[i] <= lo[i] {
			return 0
		}
		// sin(hi) - sin(lo), written so that thin strips keep their digits.
		return 2 * math.Cos((hi[i]+lo[i])/2/scale*rad) * math.Sin((hi[i]-lo[i])/2/scale*rad)
	}
	return earthRadius * earthRadius * (xr - xl) * rad * (strip(0) + 4*strip(1) + strip(2)) / 6
}

// regions turns the merged parts into the report's regions and names the
// polygons found at each.
func regions(parts []part, polygons []Polygon, domain Rect, scale float64) []Region {
	var out []Region
	for _, p := range parts {
		if p.layers == 1 || p.area <= 0 {
			continue
		}
		out = append(out, Region{
			Layers:        int(p.layers),
			Area:          p.area,
			SquareDegrees: p.degrees,
			Min:           p.min,
			Max:           p.max,
			At:            p.at,
		})
	}
	slices.SortFunc(out, func(a, b Region) int {
		for _, d := range [...]float64{b.Area - a.Area, a.At[0] - b.At[0], a.At[1] - b.At[1]} {
			switch {
			case d < 0:
				return -1
			case d > 0:
				return 1
			}
		}
		return a.Layers - b.Layers
	})
	if len(out) == 0 {
		return nil
	}

	locate := newLocator(polygons)
	for i := range out {
		region := &out[i]
		at := region.At
		region.Zones = locate.zones(at)
		if at[0] < domain.Min[0] || at[0] > domain.Max[0] || at[1] < domain.Min[1] || at[1] > domain.Max[1] {
			region.Zones = append(region.Zones, Outside)
		}
		region.At = [2]float64{at[0] / scale, at[1] / scale}
		region.Min = [2]float64{region.Min[0] / scale, region.Min[1] / scale}
		region.Max = [2]float64{region.Max[0] / scale, region.Max[1] / scale}
	}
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

// compareAt orders two segments by latitude at longitude x, which both span.
// Their y fields hold the float64 latitudes at x.
func compareAt(s, t *segment, x float64) int {
	switch d := s.y - t.y; {
	case d > orderFilter:
		return 1
	case d < -orderFilter:
		return -1
	}
	if s.ly == s.ry && t.ly == t.ry {
		switch {
		case s.ly < t.ly:
			return -1
		case s.ly > t.ly:
			return 1
		}
		return 0
	}
	// The latitude of a segment at x is n/d with
	//   n = ly*(rx-x) + ry*(x-lx)   and   d = rx-lx > 0,
	// so the order is the sign of n_s*d_t - n_t*d_s.
	height := func(g *segment) (n, d *big.Rat) {
		a := new(big.Rat).Mul(rat(g.ly), new(big.Rat).Sub(rat(g.rx), rat(x)))
		b := new(big.Rat).Mul(rat(g.ry), new(big.Rat).Sub(rat(x), rat(g.lx)))
		return a.Add(a, b), new(big.Rat).Sub(rat(g.rx), rat(g.lx))
	}
	ns, ds := height(s)
	nt, dt := height(t)
	return ns.Mul(ns, dt).Cmp(nt.Mul(nt, ds))
}

// crossingLongitude returns the longitude at which the lines through a1→a2
// and b1→b2 cross, rounded to float64 from the exact value. The lines must
// not be parallel.
func crossingLongitude(a1, a2, b1, b2 [2]float64) float64 {
	sub := func(p, q float64) *big.Rat { return new(big.Rat).Sub(rat(p), rat(q)) }
	cross := func(ux, uy, vx, vy *big.Rat) *big.Rat {
		l := new(big.Rat).Mul(ux, vy)
		return l.Sub(l, new(big.Rat).Mul(uy, vx))
	}
	ax, ay := sub(a2[0], a1[0]), sub(a2[1], a1[1])
	bx, by := sub(b2[0], b1[0]), sub(b2[1], b1[1])
	t := cross(sub(b1[0], a1[0]), sub(b1[1], a1[1]), bx, by)
	t.Quo(t, cross(ax, ay, bx, by))
	x, _ := t.Mul(t, ax).Add(t, rat(a1[0])).Float64()
	return x
}

func rat(v float64) *big.Rat {
	return new(big.Rat).SetFloat64(v)
}
