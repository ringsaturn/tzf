package coverage

import (
	"cmp"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/ringsaturn/tzf/v2/internal/robust"
	"github.com/tidwall/rtree"
)

// point is a position in the coordinates of the input.
type point = [2]float64

// before orders points by first coordinate, then by second. Edges are stored
// from the earlier end to the later one.
func before(a, b point) bool {
	return a[0] < b[0] || (a[0] == b[0] && a[1] < b[1])
}

// edge is a ring edge without its direction, stored from its earlier end to
// its later one.
type edge struct {
	ax, ay, bx, by float64
}

func (e edge) ends() (a, b point) {
	return point{e.ax, e.ay}, point{e.bx, e.by}
}

func (e edge) bounds() (lo, hi [2]float64) {
	return [2]float64{e.ax, min(e.ay, e.by)}, [2]float64{e.bx, max(e.ay, e.by)}
}

func compareEdges(e, f edge) int {
	return cmp.Or(cmp.Compare(e.ax, f.ax), cmp.Compare(e.ay, f.ay), cmp.Compare(e.bx, f.bx), cmp.Compare(e.by, f.by))
}

// load is what the analysis keeps for an edge.
type load struct {
	// weight is the cover count on the left of the edge, read from its
	// earlier end to its later one, minus the count on its right.
	weight int32
	// border keeps the edge when its weight is zero. Such an edge has the
	// same number of polygons on both sides, but they can be different
	// polygons.
	border bool
}

// add returns the load of two edges in one place, and whether anything is
// left of it.
func (l load) add(other load) (load, bool) {
	l.weight += other.weight
	l.border = l.border || other.border
	return l, l.weight != 0 || l.border
}

// edgeKey returns the key the edge between a and b is stored under and
// whether a is its earlier end.
func edgeKey(a, b point) (edge, bool) {
	if before(b, a) {
		return edge{ax: b[0], ay: b[1], bx: a[0], by: a[1]}, false
	}
	return edge{ax: a[0], ay: a[1], bx: b[0], by: b[1]}, true
}

// addEdge adds weight to the directed edge a→b. Opposite directions cancel,
// and an edge whose weight returns to zero leaves the map.
func addEdge(net map[edge]load, a, b point, weight int32) {
	key, forward := edgeKey(a, b)
	if !forward {
		weight = -weight
	}
	if l, ok := net[key].add(load{weight: weight}); ok {
		net[key] = l
	} else {
		delete(net, key)
	}
}

// areaSign returns the sign of the area an open ring encloses: positive when
// it runs counter-clockwise. float64 decides unless the sum is within its
// own rounding of zero, which is where thin rings far from the origin are;
// rational arithmetic decides those.
func areaSign(ring []point) int {
	var sum, total float64
	for i, p := range ring {
		q := ring[(i+1)%len(ring)]
		l, r := float64(p[0]*q[1]), float64(q[0]*p[1])
		sum += l - r
		total += math.Abs(l) + math.Abs(r)
	}
	if bound := areaBound(len(ring), total); sum > bound {
		return 1
	} else if sum < -bound {
		return -1
	}
	exact := new(big.Rat)
	for i, p := range ring {
		q := ring[(i+1)%len(ring)]
		exact.Add(exact, new(big.Rat).Mul(rat(p[0]), rat(q[1])))
		exact.Sub(exact, new(big.Rat).Mul(rat(q[0]), rat(p[1])))
	}
	return exact.Sign()
}

// areaBound bounds the error of the float64 shoelace sum over n points
// whose products add up to total in size. A coordinate that was rounded
// from a rational is off by 2^-53 of its size and a product by as much
// again, or by 2^-1075 when it underflows; each addition is off by 2^-53
// of the running sum.
func areaBound(n int, total float64) float64 {
	return float64(n+8) * (4.5e-16*total + 0x1p-1022)
}

// ringEdges calls yield for every edge of ring, in the direction that has
// the polygon on its left, and returns the number of edges.
func ringEdges(ring [][2]float64, hole bool, yield func(a, b point)) int {
	if n := len(ring); n > 1 && ring[0] == ring[n-1] {
		ring = ring[:n-1]
	}
	if len(ring) < 3 {
		return 0
	}
	// The polygon is on the left of a counter-clockwise exterior and of a
	// clockwise hole.
	forward := (areaSign(ring) >= 0) != hole
	edges := 0
	for i, p := range ring {
		q := ring[(i+1)%len(ring)]
		if p == q {
			continue
		}
		if forward {
			yield(p, q)
		} else {
			yield(q, p)
		}
		edges++
	}
	return edges
}

// polygonEdges calls yield for every ring edge of the polygons, with the
// polygon on its left, and returns the number of edges.
func polygonEdges(polygons []Polygon, yield func(a, b point)) int {
	edges := 0
	for _, polygon := range polygons {
		edges += ringEdges(polygon.Exterior, false, yield)
		for _, hole := range polygon.Holes {
			edges += ringEdges(hole, true, yield)
		}
	}
	return edges
}

func rat(v float64) *big.Rat {
	return new(big.Rat).SetFloat64(v)
}

// vertex is a point of the arrangement: an end of an input edge, or the
// point where two input edges cross. The coordinates of a crossing are
// rational numbers that float64 cannot hold in general; they are kept as
// they are, in x and y, and p is their rounding. For an input point x and
// y are nil and p is exact.
//
// A crossing is not rounded before the analysis is done. A rounded point is
// off the two edges it came from, the pieces that end there are bent, and a
// bent piece can cross an edge the straight one did not.
type vertex struct {
	p    point
	x, y *big.Rat
}

// rat returns the exact coordinate of v along axis.
func (v *vertex) rat(axis int) *big.Rat {
	switch {
	case v.x == nil:
		return rat(v.p[axis])
	case axis == 0:
		return v.x
	}
	return v.y
}

// compareAxis orders two vertices by their exact coordinate along axis.
func compareAxis(a, b *vertex, axis int) int {
	fa, fb := a.p[axis], b.p[axis]
	if a.x == nil && b.x == nil {
		return cmp.Compare(fa, fb)
	}
	// A rounded coordinate is within half a float64 step of the exact one.
	if math.Nextafter(fa, math.Inf(1)) < math.Nextafter(fb, math.Inf(-1)) {
		return -1
	}
	if math.Nextafter(fb, math.Inf(1)) < math.Nextafter(fa, math.Inf(-1)) {
		return 1
	}
	return a.rat(axis).Cmp(b.rat(axis))
}

// compareVertices orders vertices the way before orders points.
func compareVertices(a, b *vertex) int {
	return cmp.Or(compareAxis(a, b, 0), compareAxis(a, b, 1))
}

// orient is robust.Orient for vertices.
func orient(a, b, c *vertex) int {
	if a.x == nil && b.x == nil && c.x == nil {
		return robust.Orient(a.p, b.p, c.p)
	}
	sub := func(p, q *vertex, axis int) *big.Rat {
		return new(big.Rat).Sub(p.rat(axis), q.rat(axis))
	}
	l := new(big.Rat).Mul(sub(a, c, 0), sub(b, c, 1))
	r := new(big.Rat).Mul(sub(a, c, 1), sub(b, c, 0))
	return l.Cmp(r)
}

// arrangement holds the input edges cut into pieces that meet only at
// vertices.
type arrangement struct {
	vertices []vertex
	// pieces maps the two vertices of a piece, the earlier one first, to
	// its load.
	pieces map[[2]int32]load

	inputs    map[point]int32
	crossings map[string]int32
}

// input returns the vertex at p.
func (a *arrangement) input(p point) int32 {
	id, ok := a.inputs[p]
	if !ok {
		id = int32(len(a.vertices))
		a.inputs[p] = id
		a.vertices = append(a.vertices, vertex{p: p})
	}
	return id
}

// crossing returns the vertex where the edges a1→a2 and b1→b2 cross. They
// must cross in one point inside both.
func (a *arrangement) crossing(a1, a2, b1, b2 point) int32 {
	sub := func(p, q float64) *big.Rat { return new(big.Rat).Sub(rat(p), rat(q)) }
	cross := func(ux, uy, vx, vy *big.Rat) *big.Rat {
		l := new(big.Rat).Mul(ux, vy)
		return l.Sub(l, new(big.Rat).Mul(uy, vx))
	}
	ax, ay := sub(a2[0], a1[0]), sub(a2[1], a1[1])
	bx, by := sub(b2[0], b1[0]), sub(b2[1], b1[1])
	t := cross(sub(b1[0], a1[0]), sub(b1[1], a1[1]), bx, by)
	t.Quo(t, cross(ax, ay, bx, by))
	x := ax.Mul(ax, t).Add(ax, rat(a1[0]))
	y := ay.Mul(ay, t).Add(ay, rat(a1[1]))

	// A crossing float64 holds exactly is the same vertex as an input point
	// there.
	fx, exactX := x.Float64()
	fy, exactY := y.Float64()
	if exactX && exactY {
		return a.input(point{fx, fy})
	}
	key := x.RatString() + " " + y.RatString()
	id, ok := a.crossings[key]
	if !ok {
		id = int32(len(a.vertices))
		a.crossings[key] = id
		a.vertices = append(a.vertices, vertex{p: point{fx, fy}, x: x, y: y})
	}
	return id
}

// add puts the piece from vertex u to the later vertex v into the
// arrangement. Pieces in one place add their loads.
func (a *arrangement) add(u, v int32, l load) {
	key := [2]int32{u, v}
	if l, ok := a.pieces[key].add(l); ok {
		a.pieces[key] = l
	} else {
		delete(a.pieces, key)
	}
}

// subdivide cuts the edges of net into pieces that meet only at their ends:
// at every point where two edges cross, and at every end of one that lies
// inside another. Pieces that coincide add their weights, and pieces whose
// weights cancel are dropped unless they are borders. Edges that lay on one
// line with different ends, the two sides of a border whose rings have
// different vertices, are reduced to the stretches where they differ.
//
// One pass over the pairs of edges is enough because crossings keep their
// exact coordinates: a piece lies on the edge it was cut from, so it meets
// only what that edge met.
func subdivide(net map[edge]load) *arrangement {
	edges := make([]edge, 0, len(net))
	for e := range net {
		edges = append(edges, e)
	}
	slices.SortFunc(edges, compareEdges)
	var tree rtree.RTreeG[int32]
	for i, e := range edges {
		lo, hi := e.bounds()
		tree.Insert(lo, hi, int32(i))
	}

	arr := &arrangement{
		pieces:    make(map[[2]int32]load, len(edges)),
		inputs:    make(map[point]int32, len(edges)),
		crossings: make(map[string]int32),
	}
	// cuts holds, per edge, the vertices inside it.
	cuts := make(map[int32][]int32)
	for i, e := range edges {
		i := int32(i)
		a1, a2 := e.ends()
		lo, hi := e.bounds()
		tree.Search(lo, hi, func(_, _ [2]float64, j int32) bool {
			if j <= i {
				return true
			}
			b1, b2 := edges[j].ends()
			o1, o2 := robust.Orient(a1, a2, b1), robust.Orient(a1, a2, b2)
			o3, o4 := robust.Orient(b1, b2, a1), robust.Orient(b1, b2, a2)
			if o1*o2 < 0 && o3*o4 < 0 {
				v := arr.crossing(a1, a2, b1, b2)
				cuts[i] = append(cuts[i], v)
				cuts[j] = append(cuts[j], v)
				return true
			}
			// An end of one edge inside the other: on its line and, in the
			// order edges are stored in, strictly between its ends.
			if o1 == 0 && before(a1, b1) && before(b1, a2) {
				cuts[i] = append(cuts[i], arr.input(b1))
			}
			if o2 == 0 && before(a1, b2) && before(b2, a2) {
				cuts[i] = append(cuts[i], arr.input(b2))
			}
			if o3 == 0 && before(b1, a1) && before(a1, b2) {
				cuts[j] = append(cuts[j], arr.input(a1))
			}
			if o4 == 0 && before(b1, a2) && before(a2, b2) {
				cuts[j] = append(cuts[j], arr.input(a2))
			}
			return true
		})
	}

	for i, e := range edges {
		l := net[e]
		a, b := e.ends()
		last := arr.input(a)
		if inside := cuts[int32(i)]; len(inside) > 0 {
			// The order along an edge is the order of its points.
			slices.SortFunc(inside, func(u, v int32) int {
				return compareVertices(&arr.vertices[u], &arr.vertices[v])
			})
			for _, v := range inside {
				if v != last {
					arr.add(last, v, l)
					last = v
				}
			}
		}
		arr.add(last, arr.input(b), l)
	}
	return arr
}

// graph is the planar graph of an arrangement. Piece e has the two
// half-edges 2e, which runs from its earlier end to its later one, and 2e+1,
// which runs back. The half-edges around a face, with the face on their
// left, form one cycle for its outer boundary and one for every island in
// it.
type graph struct {
	vertices []vertex
	// origin[h] is the vertex half-edge h leaves; it arrives at origin[h^1].
	origin []int32
	// weight[e] is the cover count on the left of half-edge 2e minus the
	// count on its right.
	weight []int32
	// next[h] continues the boundary of the face on the left of h.
	next []int32
	// cycle[h] numbers the boundary h belongs to, and first[c] is one
	// half-edge of boundary c.
	cycle []int32
	first []int32

	// Filled by sweep: the cover count of the face each cycle bounds, and
	// the cycles of one face joined into one set.
	count  []int32
	parent []int32
}

func newGraph(arr *arrangement) *graph {
	keys := make([][2]int32, 0, len(arr.pieces))
	for key := range arr.pieces {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b [2]int32) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})

	g := &graph{
		vertices: arr.vertices,
		origin:   make([]int32, 0, 2*len(keys)),
		weight:   make([]int32, 0, len(keys)),
	}
	for _, key := range keys {
		g.origin = append(g.origin, key[0], key[1])
		g.weight = append(g.weight, arr.pieces[key].weight)
	}

	// The half-edges leaving each vertex, counter-clockwise.
	start := make([]int32, len(g.vertices)+1)
	for _, v := range g.origin {
		start[v+1]++
	}
	for v := range g.vertices {
		start[v+1] += start[v]
	}
	leaving := make([]int32, len(g.origin))
	fill := slices.Clone(start[:len(g.vertices)])
	for h, v := range g.origin {
		leaving[fill[v]] = int32(h)
		fill[v]++
	}
	position := make([]int32, len(g.origin))
	for v := range g.vertices {
		around := leaving[start[v]:start[v+1]]
		slices.SortFunc(around, func(h, k int32) int {
			return compareDirections(&g.vertices[v], &g.vertices[g.origin[h^1]], &g.vertices[g.origin[k^1]])
		})
		for i, h := range around {
			position[h] = int32(i)
		}
	}

	// Arriving at a vertex, the face on the left continues along the first
	// half-edge clockwise of the way back.
	g.next = make([]int32, len(g.origin))
	for h := range g.origin {
		back := int32(h) ^ 1
		v := g.origin[back]
		around := leaving[start[v]:start[v+1]]
		g.next[h] = around[(int(position[back])+len(around)-1)%len(around)]
	}

	g.cycle = make([]int32, len(g.origin))
	for h := range g.cycle {
		g.cycle[h] = -1
	}
	for h := range g.origin {
		if g.cycle[h] >= 0 {
			continue
		}
		c := int32(len(g.first))
		g.first = append(g.first, int32(h))
		for k := int32(h); g.cycle[k] < 0; k = g.next[k] {
			g.cycle[k] = c
		}
	}
	return g
}

// compareDirections orders the directions from o to p and from o to q by
// angle, counter-clockwise from the direction of increasing first
// coordinate.
func compareDirections(o, p, q *vertex) int {
	half := func(d *vertex) int {
		if c := compareAxis(d, o, 1); c > 0 || (c == 0 && compareAxis(d, o, 0) > 0) {
			return 0
		}
		return 1
	}
	if hp, hq := half(p), half(q); hp != hq {
		return hp - hq
	}
	return -orient(o, p, q)
}

func (g *graph) find(c int32) int32 {
	for g.parent[c] != c {
		g.parent[c] = g.parent[g.parent[c]]
		c = g.parent[c]
	}
	return c
}

// ring returns the corners of cycle c in order, starting from its earliest
// point, and the sign of the area it encloses: positive when it runs
// counter-clockwise. A vertex in the middle of a straight side is left out:
// the vertices of the rings on the other side of a border are not corners of
// the region.
//
// The points of crossings are rounded to float64 here, and corners that
// round to one point are given once. A ring thinner than float64 resolves
// can come out with fewer than three points or enclosing no area; the sign
// is that of the exact ring.
func (g *graph) ring(c int32) ([]point, int) {
	var ring []*vertex
	for h := g.first[c]; ; {
		ring = append(ring, &g.vertices[g.origin[h]])
		if h = g.next[h]; h == g.first[c] {
			break
		}
	}

	earliest := 0
	for i, v := range ring {
		if compareVertices(v, ring[earliest]) < 0 {
			earliest = i
		}
	}
	// The earliest point is a corner, so the scan can start there.
	corners := make([]*vertex, 0, len(ring))
	straight := func(a, b, c *vertex) bool {
		return orient(a, b, c) == 0 && compareVertices(a, b) == compareVertices(b, c)
	}
	for i := range ring {
		v := ring[(earliest+i)%len(ring)]
		for n := len(corners); n >= 2 && straight(corners[n-2], corners[n-1], v); n-- {
			corners = corners[:n-1]
		}
		corners = append(corners, v)
	}
	if n := len(corners); n >= 3 && straight(corners[n-2], corners[n-1], corners[0]) {
		corners = corners[:n-1]
	}

	points := make([]point, 0, len(corners))
	for _, v := range corners {
		if n := len(points); n == 0 || points[n-1] != v.p {
			points = append(points, v.p)
		}
	}
	if n := len(points); n > 1 && points[n-1] == points[0] {
		points = points[:n-1]
	}
	return points, vertexAreaSign(ring)
}

// vertexAreaSign is areaSign for a ring of vertices.
func vertexAreaSign(ring []*vertex) int {
	var sum, total float64
	for i, v := range ring {
		p, q := v.p, ring[(i+1)%len(ring)].p
		l, r := float64(p[0]*q[1]), float64(q[0]*p[1])
		sum += l - r
		total += math.Abs(l) + math.Abs(r)
	}
	if bound := areaBound(len(ring), total); sum > bound {
		return 1
	} else if sum < -bound {
		return -1
	}
	exact := new(big.Rat)
	for i, v := range ring {
		w := ring[(i+1)%len(ring)]
		exact.Add(exact, new(big.Rat).Mul(v.rat(0), w.rat(1)))
		exact.Sub(exact, new(big.Rat).Mul(w.rat(0), v.rat(1)))
	}
	return exact.Sign()
}

// arrange returns the graph of the edges of net with the faces counted, and
// the pieces of the faces whose count is not one.
func arrange(net map[edge]load, scale float64) (*graph, []part) {
	g := newGraph(subdivide(net))
	return g, g.sweep(1, scale)
}

// face sums the parts of one face.
type face struct {
	area, degrees float64
	// at is a point inside the face, taken from the largest of the parts
	// that have room for one.
	at   point
	room part
}

// faces returns the faces the parts belong to, by the root of their cycles.
func (g *graph) faces(parts []part) map[int32]*face {
	faces := make(map[int32]*face)
	for _, p := range parts {
		root := g.find(p.cycle)
		f := faces[root]
		if f == nil {
			f = &face{at: p.at, room: p}
			faces[root] = f
		}
		f.area += p.area
		f.degrees += p.degrees
		if p.room > f.room.room || (p.room == f.room.room && p.degrees > f.room.degrees) {
			f.at, f.room = p.at, p
		}
	}
	return faces
}

// splitOverlaps looks for borders inside the faces several polygons cover.
//
// A face of g has one cover count, but the polygons covering it can change
// inside it: where A lies over the border between B and C, the count is two
// on both sides, and the border is an edge that cancelled. source holds the
// edges of g before they were cut. The ring edges near such faces are put
// back as borders, and the faces of that graph are told apart by the
// polygons found in them. The result holds the pieces that separate
// different cover counts or different polygons; it is nil when no face has
// to be split, and g stands as it is.
func (g *graph) splitOverlaps(parts []part, source map[edge]load, polygons []Polygon, locate *locator, scale float64) *arrangement {
	near := newCells(g, parts)
	if near == nil {
		return nil
	}
	net := make(map[edge]load, len(source))
	for e, l := range source {
		net[e] = l
	}
	polygonEdges(polygons, func(a, b point) {
		key, _ := edgeKey(a, b)
		if lo, hi := key.bounds(); near.any(lo, hi) {
			l := net[key]
			l.border = true
			net[key] = l
		}
	})
	arr := subdivide(net)
	fine := newGraph(arr)
	parts = fine.sweep(1, scale)

	// The polygons of every face several cover, as one string.
	zones := make(map[int32]string)
	for root, f := range fine.faces(parts) {
		if fine.count[root] < 2 {
			continue
		}
		names := locate.zones(f.at)
		slices.Sort(names)
		zones[root] = strings.Join(names, "\x00")
	}

	out := &arrangement{vertices: arr.vertices, pieces: make(map[[2]int32]load, len(source))}
	split := false
	for e, weight := range fine.weight {
		key := [2]int32{fine.origin[2*e], fine.origin[2*e+1]}
		if weight != 0 {
			out.pieces[key] = load{weight: weight}
			continue
		}
		left, right := fine.find(fine.cycle[2*e]), fine.find(fine.cycle[2*e+1])
		if left == right || fine.count[left] < 2 {
			continue
		}
		// A face too thin to have an area in float64 has no entry and goes
		// with its neighbour.
		zl, okl := zones[left]
		zr, okr := zones[right]
		if okl && okr && zl != zr {
			out.pieces[key] = load{border: true}
			split = true
		}
	}
	if !split {
		return nil
	}
	return out
}

// cellsPerAxis is the resolution of cells. Over the whole world a cell is
// 0.35 degrees of longitude by 0.18 degrees of latitude.
const cellsPerAxis = 1024

// cells marks, on a grid, where the faces several polygons cover are. It
// answers for each of the millions of ring edges whether the edge can lie in
// such a face, and errs on the side of yes.
type cells struct {
	lo, hi point
	// per is the number of cells per unit along each axis.
	per  [2]float64
	bits []uint64
}

// newCells returns nil when no part is covered by several polygons.
func newCells(g *graph, parts []part) *cells {
	c := &cells{
		lo: point{math.Inf(1), math.Inf(1)},
		hi: point{math.Inf(-1), math.Inf(-1)},
	}
	for _, p := range parts {
		if g.count[p.cycle] < 2 {
			continue
		}
		c.lo = point{min(c.lo[0], p.lo[0]), min(c.lo[1], p.lo[1])}
		c.hi = point{max(c.hi[0], p.hi[0]), max(c.hi[1], p.hi[1])}
	}
	if c.lo[0] > c.hi[0] {
		return nil
	}
	for axis := range c.per {
		if extent := c.hi[axis] - c.lo[axis]; extent > 0 {
			c.per[axis] = cellsPerAxis / extent
		}
	}
	c.bits = make([]uint64, cellsPerAxis*cellsPerAxis/64)
	for _, p := range parts {
		if g.count[p.cycle] < 2 {
			continue
		}
		x0, x1, y0, y1 := c.span(p.lo, p.hi)
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				i := y*cellsPerAxis + x
				c.bits[i/64] |= 1 << (i % 64)
			}
		}
	}
	return c
}

// span returns the cells a box inside the grid's bounds reaches.
func (c *cells) span(lo, hi point) (x0, x1, y0, y1 int) {
	cell := func(v float64, axis int) int {
		return min(int((v-c.lo[axis])*c.per[axis]), cellsPerAxis-1)
	}
	return cell(lo[0], 0), cell(hi[0], 0), cell(lo[1], 1), cell(hi[1], 1)
}

// any reports whether the box from lo to hi reaches a marked cell.
func (c *cells) any(lo, hi point) bool {
	if hi[0] < c.lo[0] || lo[0] > c.hi[0] || hi[1] < c.lo[1] || lo[1] > c.hi[1] {
		return false
	}
	lo = point{max(lo[0], c.lo[0]), max(lo[1], c.lo[1])}
	hi = point{min(hi[0], c.hi[0]), min(hi[1], c.hi[1])}
	x0, x1, y0, y1 := c.span(lo, hi)
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			i := y*cellsPerAxis + x
			if c.bits[i/64]&(1<<(i%64)) != 0 {
				return true
			}
		}
	}
	return false
}

// sweepEdge is a piece that is not parallel to the second axis, from its
// left vertex to its right one.
type sweepEdge struct {
	id          int32
	left, right int32
	// from and to number the slab boundaries the two vertices are on.
	from, to int32
	// The rounded coordinates of the two vertices.
	lx, ly, rx, ry float64
	// slack bounds how far the float64 latitude of the piece at a slab
	// boundary can be from the exact one. Rounding a longitude moves the
	// latitude by the slope times as much.
	slack float64
	// yl and yr are the float64 latitudes at the two sides of the current
	// slab.
	yl, yr float64
}

// at returns the float64 latitude of the piece at slab boundary i, whose
// rounded longitude is x; i is -1 for a longitude inside a slab. The
// boundaries of the two ends are asked first: two boundaries can round to
// one longitude, and x then says nothing about which end is meant.
func (s *sweepEdge) at(i int32, x float64) float64 {
	switch {
	case i == s.from:
		return s.ly
	case i == s.to:
		return s.ry
	case x <= s.lx:
		return s.ly
	case x >= s.rx:
		return s.ry
	}
	return s.ly + (s.ry-s.ly)*((x-s.lx)/(s.rx-s.lx))
}

// part is the piece of a face inside one slab, between two pieces of the
// arrangement that are neighbours there. Areas are in square metres and
// square degrees, positions in the coordinates of the input.
type part struct {
	cycle         int32
	area, degrees float64
	// at is a point of the part. room says how far inside it is: 2 when it
	// is further from the two edges than float64 can misplace them, 1 when
	// float64 has it between them, 0 when the part is too thin to hold a
	// float64 point.
	at   point
	room uint8
	// lo and hi bound the part.
	lo, hi point
}

// sweep finds the cover count of every face and which cycles bound the same
// face, and returns the parts of the faces whose count is not one.
//
// The longitudes of the vertices cut the plane into slabs. Inside a slab the
// pieces do not meet, so they have one order from bottom to top. Below the
// lowest the count is baseline, and it changes by a piece's weight across
// it. The area between two neighbours belongs to one face, which the upper
// side of the lower piece and the lower side of the upper piece both bound.
func (g *graph) sweep(baseline int32, scale float64) []part {
	g.count = make([]int32, len(g.first))
	g.parent = make([]int32, len(g.first))
	known := make([]bool, len(g.first))
	for c := range g.parent {
		g.parent[c] = int32(c)
	}
	setCount := func(c, count int32) {
		if known[c] && g.count[c] != count {
			panic("coverage: one face has two cover counts")
		}
		g.count[c], known[c] = count, true
	}

	// The slab boundaries: the distinct exact longitudes of the vertices,
	// each with one vertex that is on it.
	used := make([]bool, len(g.vertices))
	for _, v := range g.origin {
		used[v] = true
	}
	var order []int32
	for v, ok := range used {
		if ok {
			order = append(order, int32(v))
		}
	}
	slices.SortFunc(order, func(u, v int32) int {
		return cmp.Or(compareAxis(&g.vertices[u], &g.vertices[v], 0), cmp.Compare(u, v))
	})
	boundary := make([]int32, len(g.vertices))
	var on []int32
	for i, v := range order {
		if i == 0 || compareAxis(&g.vertices[order[i-1]], &g.vertices[v], 0) != 0 {
			on = append(on, v)
		}
		boundary[v] = int32(len(on) - 1)
	}
	longitude := func(i int32) float64 { return g.vertices[on[i]].p[0] }

	filter := orderFilter * max(scale, 1)
	var edges []sweepEdge
	for e := range g.weight {
		l, r := g.origin[2*e], g.origin[2*e+1]
		if boundary[l] == boundary[r] {
			continue
		}
		p, q := g.vertices[l].p, g.vertices[r].p
		edges = append(edges, sweepEdge{
			id: int32(e), left: l, right: r, from: boundary[l], to: boundary[r],
			lx: p[0], ly: p[1], rx: q[0], ry: q[1],
			// Zero width in float64 gives a slack that is infinite or not
			// a number, and the exact comparison decides every time.
			slack: math.Abs(q[1]-p[1]) / (q[0] - p[0]) * 4e-16 * max(math.Abs(p[0]), math.Abs(q[0])),
		})
	}
	slices.SortStableFunc(edges, func(s, t sweepEdge) int { return cmp.Compare(s.from, t.from) })

	// compare orders two pieces by latitude at slab boundary i, which both
	// reach; ys and yt are their float64 latitudes there.
	compare := func(s, t *sweepEdge, i int32, ys, yt float64) int {
		// A slack that is not a number fails the test and leaves the
		// decision to the exact comparison.
		if d := ys - yt; math.Abs(d) > filter+s.slack+t.slack {
			return cmp.Compare(d, 0)
		}
		end := func(s *sweepEdge) *vertex {
			switch i {
			case s.from:
				return &g.vertices[s.left]
			case s.to:
				return &g.vertices[s.right]
			}
			return nil
		}
		// At an end the vertex has the latitude.
		if es, et := end(s), end(t); es != nil && et != nil {
			return compareAxis(es, et, 1)
		}
		// The latitude of a piece at longitude x is n/d with
		//   n = ly*(rx-x) + ry*(x-lx)   and   d = rx-lx > 0,
		// so the order is the sign of n_s*d_t - n_t*d_s.
		x := g.vertices[on[i]].rat(0)
		height := func(s *sweepEdge) (n, d *big.Rat) {
			l, r := &g.vertices[s.left], &g.vertices[s.right]
			a := new(big.Rat).Mul(l.rat(1), new(big.Rat).Sub(r.rat(0), x))
			b := new(big.Rat).Mul(r.rat(1), new(big.Rat).Sub(x, l.rat(0)))
			return a.Add(a, b), new(big.Rat).Sub(r.rat(0), l.rat(0))
		}
		ns, ds := height(s)
		nt, dt := height(t)
		return ns.Mul(ns, dt).Cmp(nt.Mul(nt, ds))
	}

	var (
		parts  []part
		active []*sweepEdge
		next   int
	)
	for i := int32(0); int(i)+1 < len(on); i++ {
		xl, xr := longitude(i), longitude(i+1)
		kept := active[:0]
		for _, s := range active {
			if s.to > i {
				kept = append(kept, s)
			}
		}
		active = kept
		for next < len(edges) && edges[next].from <= i {
			active = append(active, &edges[next])
			next++
		}
		for _, s := range active {
			s.yl, s.yr = s.at(i, xl), s.at(i+1, xr)
		}
		// Pieces that meet at the slab's left side are told apart at its
		// right side. The order of the previous slab is nearly the order of
		// this one, which is the case insertion sort is linear for.
		above := func(s, t *sweepEdge) bool {
			if c := compare(s, t, i, s.yl, t.yl); c != 0 {
				return c > 0
			}
			return compare(s, t, i+1, s.yr, t.yr) > 0
		}
		for a := 1; a < len(active); a++ {
			s := active[a]
			b := a
			for b > 0 && above(active[b-1], s) {
				active[b] = active[b-1]
				b--
			}
			active[b] = s
		}

		xm := xl + (xr-xl)/2
		count := baseline
		for a, lower := range active {
			// Half-edge 2e runs left to right with the face above on its
			// left; 2e+1 runs back with the face below on its left.
			setCount(g.cycle[2*lower.id+1], count)
			count += g.weight[lower.id]
			setCount(g.cycle[2*lower.id], count)
			if a+1 == len(active) {
				break
			}
			upper := active[a+1]
			from, to := g.find(g.cycle[2*lower.id]), g.find(g.cycle[2*upper.id+1])
			if from != to {
				g.parent[to] = from
			}
			// A slab between two longitudes that round to one float64 has
			// no area to report.
			if count == 1 || !(xr > xl) {
				continue
			}
			middle := func(s *sweepEdge) float64 { return s.at(-1, xm) }
			lo := [3]float64{lower.yl, middle(lower), lower.yr}
			hi := [3]float64{upper.yl, middle(upper), upper.yr}
			at, room := point{xm, lo[1] + max(hi[1]-lo[1], 0)/2}, uint8(0)
			if x := xl + atLng*(xr-xl); x > xl && x < xr {
				bottom, top := lower.at(-1, x), upper.at(-1, x)
				if y := bottom + atLat*(top-bottom); y > bottom && y < top {
					at, room = point{x, y}, 1
					if top-bottom > 4*(filter+lower.slack+upper.slack) {
						room = 2
					}
				}
			}
			parts = append(parts, part{
				cycle:   g.cycle[2*lower.id],
				area:    sphereArea(xl/scale, xr/scale, lo, hi, scale),
				degrees: (max(hi[0]-lo[0], 0) + max(hi[2]-lo[2], 0)) / 2 * (xr - xl) / (scale * scale),
				at:      at,
				room:    room,
				lo:      point{xl, min(lo[0], lo[2])},
				hi:      point{xr, max(hi[0], hi[2])},
			})
		}
		if count != baseline {
			panic("coverage: the cover count does not return to its start")
		}
	}
	return parts
}

// sphereArea returns the area in square metres between two edges over the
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
