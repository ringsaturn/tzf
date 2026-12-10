package topology

import (
	"cmp"
	"slices"

	"github.com/ringsaturn/orb"
	"github.com/ringsaturn/orb/planar"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
	"github.com/ringsaturn/tzf/v2/internal/robust"
)

// Topologically consistent Douglas-Peucker, after
//
//	Alan Saalfeld (1999). Topologically Consistent Line Simplification with
//	the Douglas-Peucker Algorithm. Cartography and Geographic Information
//	Science 26(1), 7-18. https://doi.org/10.1559/152304099782424901
//
// Plain Douglas-Peucker processes one path at a time: it replaces a stretch
// of the path by the chord between its ends when every vertex in between is
// within epsilon of the chord. The test does not take the other paths into
// account, so a chord can end up on the far side of a neighbouring border,
// or of another part of its own ring. The two then cross, and between the
// crossings they are in the opposite order: an area both polygons covered
// is covered by neither, or a ring intersects itself.
//
// The stretch and its chord enclose a region. Replacing the stretch by the
// chord moves the path across exactly that region, so the only vertices
// whose side of the path changes are the ones inside it. If the region holds
// no vertex of any other path, no other path can enter it: to get in, an
// edge would have to cross the chord and then end inside (a vertex), cross
// the chord again (two straight lines cross once) or cross the stretch
// itself (the source paths do not cross). The same holds for the chords the
// other paths are replaced by, as long as each of them passes the test
// against the source vertices: if two chords crossed, one of them would
// have an end of the other's stretch inside its region.
//
// So a chord that is within epsilon is accepted only when its region is
// empty of other vertices; otherwise the stretch is split at its furthest
// vertex and both halves are tried again, as Douglas-Peucker does for a
// chord out of tolerance. A single source edge always passes, so this ends.
// The test uses the source vertices, not the simplified form of the other
// paths, which makes the result independent of the order paths are
// simplified in and lets both rings along a border share one result.
//
// Consequences: the simplified borders cross only where the source borders
// do, and every face of the source arrangement keeps the same neighbours
// and the same number of polygons covering it. Simplification cannot turn a
// covered area into an uncovered one. On TBB 2026f at epsilon 0.001 the
// test rejects 550 chords, and the output has no crossing edges and no
// uncovered region. Plain Douglas-Peucker on the same prepared source
// leaves 129 crossing edge pairs and 17 uncovered regions (36,076 m²).
//
// The paper assumes input that has been topologically edited. The timezone
// polygons come with no such guarantee, and the test here differs from the
// paper's in several places; README.md of this package lists them under
// "Differences from Saalfeld (1999)".

// vertexGridRow is the height in degrees of one row of the vertex grid. A
// chord's bounding box is a few epsilons tall, so a query touches few rows.
const vertexGridRow = 0.004

// vertexGrid holds the distinct coordinates of all ring vertices for box
// queries: sorted into rows of latitude, each row sorted by longitude, 9
// bytes per vertex.
type vertexGrid struct {
	// points lists the vertices as (lng, lat), by row, then lng, then lat.
	points [][2]float32
	// uses counts the ring vertices at each point, capped at 255.
	uses []uint8
	// rowStart[r] is the index of the first point of row r; the last entry
	// is len(points).
	rowStart []int32
}

func vertexGridRowOf(lat float32) int {
	rows := int(180/vertexGridRow) + 1
	return min(max(int((float64(lat)+90)/vertexGridRow), 0), rows-1)
}

// openRingView returns the ring without its closing vertex. Unlike
// ringUniquePoints it shares the ring's storage, for read-only passes over
// every vertex of the data.
func openRingView(points []*pb.Point) []*pb.Point {
	if n := len(points); n > 1 && samePoint(points[0], points[n-1]) {
		return points[:n-1]
	}
	return points
}

func newVertexGrid(rings map[ringRef]*ringData) *vertexGrid {
	rows := int(180/vertexGridRow) + 1
	starts := make([]int32, rows+1)
	for _, ring := range rings {
		for _, point := range openRingView(ring.Points) {
			starts[vertexGridRowOf(point.Lat)+1]++
		}
	}
	for row := range rows {
		starts[row+1] += starts[row]
	}
	all := make([][2]float32, starts[rows])
	next := slices.Clone(starts[:rows])
	for _, ring := range rings {
		for _, point := range openRingView(ring.Points) {
			row := vertexGridRowOf(point.Lat)
			all[next[row]] = [2]float32{point.Lng, point.Lat}
			next[row]++
		}
	}

	grid := &vertexGrid{rowStart: make([]int32, rows+1)}
	for row := range rows {
		grid.rowStart[row] = int32(len(grid.points))
		points := all[starts[row]:starts[row+1]]
		slices.SortFunc(points, func(a, b [2]float32) int {
			return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
		})
		for i, point := range points {
			if i > 0 && point == points[i-1] {
				if last := len(grid.uses) - 1; grid.uses[last] < 255 {
					grid.uses[last]++
				}
				continue
			}
			grid.points = append(grid.points, point)
			grid.uses = append(grid.uses, 1)
		}
	}
	grid.rowStart[rows] = int32(len(grid.points))
	return grid
}

// row returns the points of one row.
func (g *vertexGrid) row(row int) [][2]float32 {
	return g.points[g.rowStart[row]:g.rowStart[row+1]]
}

// usesOf returns how many ring vertices have the coordinates of point.
func (g *vertexGrid) usesOf(point *pb.Point) int {
	row := vertexGridRowOf(point.Lat)
	points := g.row(row)
	i, found := slices.BinarySearchFunc(points, [2]float32{point.Lng, point.Lat}, func(a, b [2]float32) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	if !found {
		return 0
	}
	return int(g.uses[int(g.rowStart[row])+i])
}

// search calls fn with every vertex in the closed box until fn returns
// false.
func (g *vertexGrid) search(minLng, minLat, maxLng, maxLat float32, fn func(vertex orb.Point) bool) {
	for row := vertexGridRowOf(minLat); row <= vertexGridRowOf(maxLat); row++ {
		points := g.row(row)
		first, _ := slices.BinarySearchFunc(points, minLng, func(point [2]float32, lng float32) int {
			return cmp.Compare(point[0], lng)
		})
		for _, point := range points[first:] {
			if point[0] > maxLng {
				break
			}
			if point[1] < minLat || point[1] > maxLat {
				continue
			}
			if !fn(orb.Point{float64(point[0]), float64(point[1])}) {
				return
			}
		}
	}
}

// pinTouchingVertices fixes the vertices that share their coordinates with
// a ring vertex they are not paired with, and returns how many it fixed. A
// vertex inside a shared chain is paired with one vertex of every other ring
// of its group; any other vertex is expected to be alone at its coordinates.
// Where that is not so, the vertex must be kept: the consistency test below
// treats a path's own vertices as part of the path, which is only correct
// when no other ring passes through them.
//
// Two rings that meet in a point without sharing an edge make that point a
// node, which markFixedVertices has fixed already (TBB 2026f has 8 such
// vertices). What is left for this function is a ring that runs along one
// of its own edges a second time: such an edge is not marked as shared, and
// its vertices are no nodes.
func pinTouchingVertices(rings map[ringRef]*ringData, vertices *vertexGrid) int {
	pinned := 0
	for _, ring := range rings {
		unique := openRingView(ring.Points)
		n := len(unique)
		if len(ring.Edges) != n {
			continue
		}
		for idx, point := range unique {
			if _, fixed := ring.Fixed[idx]; fixed {
				continue
			}
			expected := 1
			if prev, next := ring.Edges[(idx-1+n)%n], ring.Edges[idx]; prev.Shared && next.Shared && next.Group != nil {
				expected = len(next.Group.Rings)
			}
			if vertices.usesOf(point) > expected {
				ring.Fixed[idx] = struct{}{}
				pinned++
			}
		}
	}
	return pinned
}

// chordPath is an open path being simplified, with what the consistency
// test needs to recognise the path's own vertices.
type chordPath struct {
	line []orb.Point
	// index maps a vertex to its position in line. It is built on the first
	// test of a long stretch; short stretches are scanned.
	index map[orb.Point]int32
}

// chordScanLimit is the stretch length up to which own vertices are found
// by scanning.
const chordScanLimit = 16

// interior reports whether vertex is one of line[start+1 .. end-1].
func (p *chordPath) interior(vertex orb.Point, start, end int) bool {
	if end-start <= chordScanLimit {
		return slices.Contains(p.line[start+1:end], vertex)
	}
	if p.index == nil {
		p.index = make(map[orb.Point]int32, len(p.line))
		for i, point := range p.line {
			p.index[point] = int32(i)
		}
	}
	i, ok := p.index[vertex]
	return ok && int(i) > start && int(i) < end
}

// chordBlocked reports whether replacing line[start..end] by the chord
// between its two ends would move the path across a vertex: one that is not
// a vertex of the stretch itself and lies in the closed region between the
// stretch and the chord. Every vertex of the stretch must be within epsilon
// of the chord, which is the case when Douglas-Peucker would accept it.
func (g *vertexGrid) chordBlocked(path *chordPath, start, end int, epsilon float64) bool {
	stretch := path.line[start : end+1]
	a, b := stretch[0], stretch[len(stretch)-1]
	lo, hi := a, a
	for _, point := range stretch[1:] {
		lo = orb.Point{min(lo[0], point[0]), min(lo[1], point[1])}
		hi = orb.Point{max(hi[0], point[0]), max(hi[1], point[1])}
	}
	// The region is inside the hull of the stretch, and the hull is within
	// epsilon of the chord because every vertex of the stretch is.
	limit := epsilon * epsilon * (1 + 1e-9)

	blocked := false
	g.search(float32(lo[0]), float32(lo[1]), float32(hi[0]), float32(hi[1]), func(vertex orb.Point) bool {
		if vertex == a || vertex == b ||
			planar.DistanceFromSegmentSquared(a, b, vertex) > limit ||
			path.interior(vertex, start, end) {
			return true
		}
		blocked = enclosed(stretch, vertex)
		return !blocked
	})
	return blocked
}

// enclosed reports whether point is inside or on the closed curve formed by
// the open path and the chord from its last vertex back to its first. A
// curve that winds around the point in any way counts, and so does a point
// on the curve. The predicates are exact: a vertex on a meridian border is
// exactly on the chord of a path along that meridian.
func enclosed(path []orb.Point, point orb.Point) bool {
	winding := 0
	for i, from := range path {
		to := path[(i+1)%len(path)]
		switch {
		case from[1] <= point[1] && to[1] > point[1]:
			switch robust.Orient(from, to, point) {
			case 1:
				winding++
			case 0:
				return true
			}
		case from[1] > point[1] && to[1] <= point[1]:
			switch robust.Orient(from, to, point) {
			case -1:
				winding--
			case 0:
				return true
			}
		case from[1] == point[1] && to[1] == point[1]:
			// An edge along the point's latitude.
			if min(from[0], to[0]) <= point[0] && point[0] <= max(from[0], to[0]) {
				return true
			}
		}
	}
	return winding != 0
}

// simplifyOpenPath simplifies an open path with Douglas-Peucker, keeping the
// first and last vertex. With vertices set, a chord within epsilon is also
// required to pass chordBlocked; a chord that does not is split like one out
// of tolerance. Without vertices this is plain Douglas-Peucker, with the
// same arithmetic and the same choice among equally distant vertices as the
// orb library's.
func simplifyOpenPath(points []*pb.Point, epsilon float64, vertices *vertexGrid, stats *Stats) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	if len(points) <= minSimplifyPoints {
		return clonePoints(points)
	}

	path := &chordPath{line: make([]orb.Point, len(points))}
	for i, point := range points {
		path.line[i] = orb.Point{float64(point.Lng), float64(point.Lat)}
	}
	line := path.line
	keep := make([]bool, len(line))
	keep[0], keep[len(line)-1] = true, true
	kept := 2

	stack := []int{0, len(line) - 1}
	for len(stack) > 0 {
		start, end := stack[len(stack)-2], stack[len(stack)-1]
		furthest, at := 0.0, 0
		for i := start + 1; i < end; i++ {
			if distance := planar.DistanceFromSegmentSquared(line[start], line[end], line[i]); distance > furthest {
				furthest, at = distance, i
			}
		}
		split := furthest > epsilon*epsilon
		if !split && end-start > 1 && vertices != nil && vertices.chordBlocked(path, start, end, epsilon) {
			split = true
			if at == 0 {
				// Every vertex is on the chord; any of them will do.
				at = start + (end-start)/2
			}
			if stats != nil {
				stats.ChordsRejected++
			}
		}
		if !split {
			stack = stack[:len(stack)-2]
			continue
		}
		keep[at] = true
		kept++
		stack[len(stack)-1] = at
		stack = append(stack, at, end)
	}

	output := make([]*pb.Point, 0, kept)
	for i, point := range points {
		if keep[i] {
			output = append(output, clonePoint(point))
		}
	}
	return output
}
