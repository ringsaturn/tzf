// Package topology provides topology-aware polygon simplification and
// deduplication for timezone boundary data.
package topology

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strconv"

	"github.com/ringsaturn/orb"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
	"github.com/tidwall/rtree"
)

// snapTolerance is how far off a neighbour's edge the source data may place
// a vertex that is meant to lie on it: upstream rounds the coordinates of
// each polygon to a 1e-6 degree grid separately.
const snapTolerance = 1e-6

// snapSpacingFactor scales the float32 spacing added to snapTolerance. The
// pipeline stores coordinates as float32, which moves each one by up to half
// the spacing between adjacent float32 values. For a vertex and the two ends
// of an edge that adds up to at most sqrt(2) spacings of distance between
// the vertex and the edge.
const snapSpacingFactor = 1.5

// maxSnapTolerance is the largest value snapToleranceFor returns for
// coordinates within ±256 degrees, where the float32 spacing is 2^-16.
const maxSnapTolerance = snapTolerance + snapSpacingFactor/65536

// selfIntersectionMaxPoints is the maximum number of unique points in a
// simplified ring for which the O(n²) self-intersection check is run.
// Larger rings are skipped because they rarely self-intersect after D-P
// and the check would dominate processing time.
const selfIntersectionMaxPoints = 100

// Minimum number of points in an open path before attempting Douglas-Peucker.
// Paths this short have at most one interior vertex, so simplification cannot
// meaningfully reduce them and risks destabilising degenerate rings.
// Kept deliberately low so that correctly-merged shared chains get simplified.
const minSimplifyPoints = 4

// belowResolutionFactor sets the extent guard on open paths: a segment whose
// bounding box is at most this many epsilons wide and tall is passed through
// unchanged. Such a feature is below the resolution the simplifier targets —
// Douglas-Peucker would legitimately fold it onto its chord, and a ring made
// of such segments collapses to a few vertices while the tiny holes inside
// it fall back to source and escape (TBB 2026d: a 230 m Asia/Hong_Kong
// polygon with 22 building holes). Passing the source through instead keeps
// the ring valid and, because the guard is per segment, both sides of a
// shared border see the same vertices. Swept on 2026c/2026d: fallbacks and
// re-simplified partners bottom out between 3 and 4, and beyond 4 retained
// points and file size grow again for no further gain.
const belowResolutionFactor = 4

type ringRef struct {
	TimezoneIdx int
	PolygonIdx  int
	HoleIdx     int
}

type edgeUse struct {
	Ring     ringRef
	EdgeIdx  int
	From     pointKey
	To       pointKey
	Reversed bool
}

// edgeMeta describes one edge of a ring. Shared is set when other rings use
// the same edge, in either direction; Group then names the rings that do,
// this one included. Edges used by the same rings have the same Group.
type edgeMeta struct {
	Shared bool
	Group  *ringGroup
}

// ringGroup is the set of rings that use an edge, in ringRef order.
type ringGroup struct {
	Rings []ringRef
}

type pointKey struct {
	Lng float32
	Lat float32
}

type edgeKey struct {
	A pointKey
	B pointKey
}

type ringData struct {
	Points      []*pb.Point
	OriginalLen int
	Edges       []edgeMeta
	Fixed       map[int]struct{}
}

type vertexRef struct {
	Ring  ringRef
	Point *pb.Point
}

type insertCandidate struct {
	Point *pb.Point
	T     float64
}

type sharedSegmentKey struct {
	Signature string
}

type Stats struct {
	InputRings              int
	InputPoints             int
	SnappedRings            int
	SnappedInsertedVertices int
	FixedVertices           int
	// TouchVertices counts the vertices fixed by pinTouchingVertices: those
	// that are no node and still share their coordinates with a ring vertex
	// outside their shared chain.
	TouchVertices int
	// ChordsRejected counts the chords within epsilon that Douglas-Peucker
	// had to split because they would have passed over another vertex.
	ChordsRejected          int
	RingsNoFixed            int
	RingsOneFixed           int
	RingsMultiFixed         int
	RingsFallbackOriginal   int
	RingsFallbackPoints     int
	RingsFallbackHoleEscape int
	RingsResimplified       int
	Segments                int
	SharedSegments          int
	SharedCacheHits         int
	SharedCacheMisses       int
	SegmentsSkippedShort    int
	SegmentsSkippedSmall    int
	SegmentInputPoints      int
	SegmentOutputPoints     int
	SegmentPointsLE10       int
	SegmentPointsLE25       int
	SegmentPointsLE50       int
	SegmentPointsLE100      int
	SegmentPointsGT100      int
}

func (s Stats) String() string {
	skippedPct := percent(s.SegmentsSkippedShort, s.Segments)
	smallPct := percent(s.SegmentsSkippedSmall, s.Segments)
	sharedPct := percent(s.SharedSegments, s.Segments)
	cacheHitPct := percent(s.SharedCacheHits, s.SharedCacheHits+s.SharedCacheMisses)
	segmentReduction := percent(s.SegmentInputPoints-s.SegmentOutputPoints, s.SegmentInputPoints)
	return fmt.Sprintf(
		"topology_rings: total=%d no_fixed=%d one_fixed=%d multi_fixed=%d fallback=%d hole_escape=%d resimplified=%d\n"+
			"topology_points: input=%d snapped_inserted=%d fallback_points=%d fixed_vertices=%d touch_vertices=%d chords_rejected=%d\n"+
			"topology_segments: total=%d shared=%d(%.2f%%) skipped_short=%d(%.2f%%) skipped_small=%d(%.2f%%) cache_hits=%d cache_misses=%d cache_hit_rate=%.2f%%\n"+
			"topology_segment_points: input=%d output=%d reduction=%.2f%%\n"+
			"topology_segment_length_buckets: le10=%d le25=%d le50=%d le100=%d gt100=%d",
		s.InputRings,
		s.RingsNoFixed,
		s.RingsOneFixed,
		s.RingsMultiFixed,
		s.RingsFallbackOriginal,
		s.RingsFallbackHoleEscape,
		s.RingsResimplified,
		s.InputPoints,
		s.SnappedInsertedVertices,
		s.RingsFallbackPoints,
		s.FixedVertices,
		s.TouchVertices,
		s.ChordsRejected,
		s.Segments,
		s.SharedSegments,
		sharedPct,
		s.SegmentsSkippedShort,
		skippedPct,
		s.SegmentsSkippedSmall,
		smallPct,
		s.SharedCacheHits,
		s.SharedCacheMisses,
		cacheHitPct,
		s.SegmentInputPoints,
		s.SegmentOutputPoints,
		segmentReduction,
		s.SegmentPointsLE10,
		s.SegmentPointsLE25,
		s.SegmentPointsLE50,
		s.SegmentPointsLE100,
		s.SegmentPointsGT100,
	)
}

func Do(input *pb.Timezones, epsilon float64) *pb.Timezones {
	output, _ := DoWithStats(input, epsilon)
	return output
}

func DoWithStats(input *pb.Timezones, epsilon float64) (*pb.Timezones, Stats) {
	output, _, stats := DoWithStatsAndBaseline(input, epsilon)
	return output, stats
}

// PrepareBaseline returns the normalized, topology-snapped geometry used as
// the source for topology-aware simplification. It is useful when comparing a
// previously generated simplified dataset with its original source data.
func PrepareBaseline(input *pb.Timezones) *pb.Timezones {
	if input == nil {
		return nil
	}
	return prepareBaseline(input, nil)
}

// DoWithStatsAndBaseline returns the simplified data and the normalized,
// topology-snapped geometry that was actually passed to the simplifier. The
// baseline is useful for measuring simplification error because every retained
// output vertex has an exact counterpart in it.
func DoWithStatsAndBaseline(input *pb.Timezones, epsilon float64) (*pb.Timezones, *pb.Timezones, Stats) {
	return simplifyTimezones(input, epsilon, true)
}

// simplifyTimezones is DoWithStatsAndBaseline with the consistency test of
// Douglas-Peucker (consistent.go) switchable. With it, a ring can no longer
// fold over itself or over its holes. The fallbacks below predate it and
// stay as checks on the result; tests reach the ones it made unreachable by
// switching it off.
func simplifyTimezones(input *pb.Timezones, epsilon float64, consistent bool) (*pb.Timezones, *pb.Timezones, Stats) {
	stats := Stats{}
	if input == nil {
		return nil, nil, stats
	}

	output := prepareBaseline(input, &stats)
	baseline := normalizeTimezones(output)
	rings, edgeIndex := collectRings(output)
	stats.InputRings = len(rings)
	for _, ring := range rings {
		stats.InputPoints += ring.OriginalLen
	}
	markSharedEdges(rings, edgeIndex)
	markFixedVertices(rings, vertexDegrees(edgeIndex), &stats)
	var vertices *vertexGrid
	if consistent {
		vertices = newVertexGrid(rings)
		stats.TouchVertices = pinTouchingVertices(rings, vertices)
	}
	sharedCache := make(map[sharedSegmentKey][]*pb.Point)

	// Rings are visited in a fixed order so that the first writer of every
	// shared chain, and with it the output, is deterministic.
	//
	// A ring that fails simplification is restored to its baseline geometry.
	// Restoring one side of a shared border alone would break the topology
	// the shared cache exists to preserve, so the restored ring pins its
	// shared chains in the cache to their source vertices and the partner
	// rings are simplified again; they pick the pinned chains up and keep
	// their other chains as before. A re-simplified partner can fail in turn,
	// so this iterates until no ring is restored. Every ring is restored at
	// most once, so the loop terminates. Stats describe the first pass;
	// later passes only add to the fallback and resimplified counters.
	pending := sortedRingRefs(rings)
	restored := make(map[ringRef]struct{})
	for pass := 0; len(pending) > 0; pass++ {
		passStats := &stats
		if pass > 0 {
			passStats = nil
			stats.RingsResimplified += len(pending)
		}
		var fallbacks []ringRef
		for _, ref := range pending {
			result, ok := simplifyRingChecked(rings[ref], epsilon, vertices, sharedCache, passStats)
			if !ok {
				fallbacks = append(fallbacks, ref)
				continue
			}
			assignRing(output, ref, result)
		}
		fallbacks = append(fallbacks, escapedHoleRings(output, restored, &stats)...)

		pending = pending[:0]
		for _, ref := range fallbacks {
			if _, done := restored[ref]; done {
				continue
			}
			restored[ref] = struct{}{}
			ring := rings[ref]
			stats.RingsFallbackOriginal++
			stats.RingsFallbackPoints += ring.OriginalLen
			assignRing(output, ref, cloneRing(ring.Points))
			for _, partner := range pinSourceSegments(ring, sharedCache) {
				if _, done := restored[partner]; !done {
					pending = append(pending, partner)
				}
			}
		}
		pending = uniqueSortedRingRefs(pending)
	}
	normalizeWindings(output)

	return output, baseline, stats
}

// simplifyRingChecked simplifies one ring and reports whether the result is
// usable. It is not when the ring collapsed to fewer than 3 unique points,
// when two non-adjacent points became identical after float32 rounding
// (a zero-length edge the validator would reject), or when a complex local
// shape such as a building outline folded into a self-intersecting polygon
// because epsilon is large relative to the feature. The O(n²) intersection
// check is skipped for large rings, which rarely self-intersect after
// Douglas-Peucker.
func simplifyRingChecked(ring *ringData, epsilon float64, vertices *vertexGrid, sharedCache map[sharedSegmentKey][]*pb.Point, stats *Stats) ([]*pb.Point, bool) {
	result := cleanRing(simplifyRing(ring, epsilon, vertices, sharedCache, stats))
	unique := ringUniquePoints(result)
	switch {
	case len(unique) < 3:
		return nil, false
	case ringHasZeroLengthEdge(unique):
		return nil, false
	case len(unique) <= selfIntersectionMaxPoints && hasSelfIntersection(unique):
		return nil, false
	}
	return result, true
}

// escapedHoleRings returns the rings to restore so that every exterior's
// bounding box contains its holes, an invariant per-ring simplification
// cannot see and the embed encoder enforces (a polygon's bbox is its
// exterior's). With epsilon large relative to the polygon, the exterior
// collapses to a few vertices while its tiny holes, fallen back to source,
// keep their shape and stick out of it. The check is bbox-based, not
// point-in-ring, on purpose: hole vertices on a simplified shared chain sit
// a hair outside the exterior by construction, and restoring a continent
// sized exterior for that would undo most of the reduction. The exterior is
// restored first; a hole still outside a restored exterior follows on the
// next pass. Rings already restored are never returned, so this converges.
func escapedHoleRings(output *pb.Timezones, restored map[ringRef]struct{}, stats *Stats) []ringRef {
	var refs []ringRef
	for tzIdx, tz := range output.Timezones {
		for polyIdx, poly := range tz.Polygons {
			if len(poly.Holes) == 0 {
				continue
			}
			ext := ringBound(poly.Points)
			extRef := ringRef{TimezoneIdx: tzIdx, PolygonIdx: polyIdx, HoleIdx: -1}
			_, extRestored := restored[extRef]
			for holeIdx, hole := range poly.Holes {
				if boundContains(ext, ringBound(hole.Points)) {
					continue
				}
				ref := extRef
				if extRestored {
					ref.HoleIdx = holeIdx
				}
				if _, done := restored[ref]; done {
					continue
				}
				refs = append(refs, ref)
				stats.RingsFallbackHoleEscape++
				if !extRestored {
					break
				}
			}
		}
	}
	return refs
}

// pinSourceSegments pins every shared chain of a ring that was restored to
// its baseline geometry to the chain's source vertices, so the partner rings
// emit the same vertices along it, and returns those partners. Chains the
// cache cannot key (mixed partners) are skipped: their partner segments
// never went through the cache either.
func pinSourceSegments(ring *ringData, sharedCache map[sharedSegmentKey][]*pb.Point) []ringRef {
	partners := make(map[ringRef]struct{})
	walkRingSegments(ring, nil, func(segment []*pb.Point, edges []edgeMeta) []*pb.Point {
		key, reversed, ok := sharedSegmentCacheKey(segment, edges)
		if !ok {
			return segment
		}
		if group := edges[0].Group; group != nil {
			for _, partner := range group.Rings {
				partners[partner] = struct{}{}
			}
		}
		if reversed {
			sharedCache[key] = reverseOpenPath(segment)
		} else {
			sharedCache[key] = clonePoints(segment)
		}
		return segment
	})
	return sortedRingRefs(partners)
}

func compareRingRef(a, b ringRef) int {
	if c := cmp.Compare(a.TimezoneIdx, b.TimezoneIdx); c != 0 {
		return c
	}
	if c := cmp.Compare(a.PolygonIdx, b.PolygonIdx); c != 0 {
		return c
	}
	return cmp.Compare(a.HoleIdx, b.HoleIdx)
}

func sortedRingRefs[V any](set map[ringRef]V) []ringRef {
	refs := make([]ringRef, 0, len(set))
	for ref := range set {
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, compareRingRef)
	return refs
}

func uniqueSortedRingRefs(refs []ringRef) []ringRef {
	slices.SortFunc(refs, compareRingRef)
	return slices.CompactFunc(refs, func(a, b ringRef) bool { return a == b })
}

func ringBound(points []*pb.Point) orb.Bound {
	b := orb.Bound{Min: orb.Point{math.Inf(1), math.Inf(1)}, Max: orb.Point{math.Inf(-1), math.Inf(-1)}}
	for _, point := range points {
		b = b.Extend(orb.Point{float64(point.Lng), float64(point.Lat)})
	}
	return b
}

func boundContains(outer, inner orb.Bound) bool {
	return outer.Min[0] <= inner.Min[0] && outer.Min[1] <= inner.Min[1] &&
		outer.Max[0] >= inner.Max[0] && outer.Max[1] >= inner.Max[1]
}

func prepareBaseline(input *pb.Timezones, stats *Stats) *pb.Timezones {
	output := normalizeTimezones(input)
	// Normalize winding order before topology analysis so that adjacent rings
	// always traverse their shared boundary in opposite directions. Without this,
	// hole rings stored with incorrect CCW winding (instead of CW) appear to share
	// edges in the same direction as the adjacent exterior ring, causing them to be
	// misclassified as disputed-territory overlaps and skipped.
	normalizeWindings(output)
	snapVertices(output, stats)
	// Remove zero-length edges (adjacent identical points, including wrap-around)
	// before topology analysis. Such edges exist in some source rings (e.g. the
	// Macau border-crossing building outline). markSharedEdges treats them as
	// same-direction and skips them, preventing isEntirelyShared from recognising
	// complete enclave pairs and causing independent simplification of partner rings.
	removeZeroLengthEdges(output)
	return output
}

// removeZeroLengthEdges removes the edges between adjacent vertices that are
// one point by samePoint, the wrap-around included: exact duplicates, and
// pairs under 1e-6 degrees apart, which upstream writes as two vertices and
// float32 still tells apart below 16 degrees.
//
// Which vertex of such a pair survives must not depend on the ring. The two
// rings along a border run in opposite directions; if each dropped the first
// vertex of the pair in its own order, they would keep different vertices,
// the border would no longer be shared and its two sides would differ by up
// to 1e-6 degrees. So the vertices to merge are collected over all rings
// first and every ring replaces them by the same representative.
func removeZeroLengthEdges(input *pb.Timezones) {
	// Merging can bring two vertices next to each other that are one point
	// again, so repeat until none is left. Every round with something to
	// merge reduces the number of distinct vertices.
	for {
		merged := nearDuplicateVertices(input)
		for _, tz := range input.Timezones {
			for _, poly := range tz.Polygons {
				poly.Points = cleanRingRemoveZeroEdges(poly.Points, merged)
				for _, hole := range poly.Holes {
					hole.Points = cleanRingRemoveZeroEdges(hole.Points, merged)
				}
			}
		}
		if len(merged) == 0 {
			return
		}
	}
}

// vertexCoord is a vertex exactly as stored. Unlike pointKey it keeps -180
// and +180 apart: it names coordinates to write back into rings.
type vertexCoord struct {
	Lng, Lat float32
}

func (c vertexCoord) less(other vertexCoord) bool {
	if c.Lng != other.Lng {
		return c.Lng < other.Lng
	}
	return c.Lat < other.Lat
}

// nearDuplicateVertices maps every vertex that is adjacent, in some ring, to
// a different vertex that is the same point by samePoint to the vertex that
// stands in for it. Vertices linked through such pairs all get the same
// representative, the smallest by longitude, then latitude. Representatives
// themselves are not in the map.
func nearDuplicateVertices(input *pb.Timezones) map[vertexCoord]vertexCoord {
	parent := make(map[vertexCoord]vertexCoord)
	find := func(c vertexCoord) vertexCoord {
		for {
			p, ok := parent[c]
			if !ok || p == c {
				return c
			}
			c = p
		}
	}
	link := func(points []*pb.Point) {
		unique := ringUniquePoints(points)
		if len(unique) < 3 {
			return
		}
		for i, point := range unique {
			next := unique[(i+1)%len(unique)]
			a := vertexCoord{Lng: point.Lng, Lat: point.Lat}
			b := vertexCoord{Lng: next.Lng, Lat: next.Lat}
			if a == b || !samePoint(point, next) {
				continue
			}
			a, b = find(a), find(b)
			switch {
			case a == b:
			case a.less(b):
				parent[b] = a
			default:
				parent[a] = b
			}
		}
	}
	for _, tz := range input.Timezones {
		for _, poly := range tz.Polygons {
			link(poly.Points)
			for _, hole := range poly.Holes {
				link(hole.Points)
			}
		}
	}

	merged := make(map[vertexCoord]vertexCoord, len(parent))
	for c := range parent {
		merged[c] = find(c)
	}
	return merged
}

func normalizeWindings(input *pb.Timezones) {
	for _, timezone := range input.Timezones {
		for _, polygon := range timezone.Polygons {
			polygon.Points = normalizeRingWinding(polygon.Points, false)
			for _, hole := range polygon.Holes {
				hole.Points = normalizeRingWinding(hole.Points, true)
			}
		}
	}
}

func normalizeRingWinding(points []*pb.Point, isHole bool) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	unique := ringUniquePoints(points)
	if len(unique) < 3 {
		return cloneRing(points)
	}
	area := signedArea(unique)
	if isHole && area < 0 {
		return cloneRing(points)
	}
	if !isHole && area > 0 {
		return cloneRing(points)
	}
	reversed := reverseOpenPath(unique)
	return closeRing(reversed)
}

func cleanRing(points []*pb.Point) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	cleaned := make([]*pb.Point, 0, len(points))
	for _, point := range points {
		if len(cleaned) > 0 && samePoint(cleaned[len(cleaned)-1], point) {
			continue
		}
		cleaned = append(cleaned, clonePoint(point))
	}
	if len(cleaned) > 1 && samePoint(cleaned[0], cleaned[len(cleaned)-1]) {
		cleaned = cleaned[:len(cleaned)-1]
	}
	return closeRing(cleaned)
}

// snapVertices inserts into every ring edge the vertices of other rings that
// lie on it, so that borders drawn with different vertex sets end up as
// identical, shareable edges. "On it" is judged at the precision the
// coordinates are stored at (snapToleranceFor): a junction vertex that only
// float32 rounding moved off its neighbour's edge would otherwise leave a
// sliver there, uncovered or covered twice, and stay unshared.
func snapVertices(input *pb.Timezones, stats *Stats) {
	// A single snapping pass is intentional. The source data is expected to be
	// nearly aligned already, so inserting first-order T-junction vertices is
	// enough for the shared-edge reconstruction that follows. Recursive snapping
	// would add noticeable cost and is only needed if newly inserted vertices
	// must trigger more insertions on other rings.
	ringPoints := map[ringRef][]*pb.Point{}
	ringVertices := map[ringRef]map[pointKey]struct{}{}
	allVertices := make([]vertexRef, 0)

	for timezoneIdx, timezone := range input.Timezones {
		for polygonIdx, polygon := range timezone.Polygons {
			ref := ringRef{TimezoneIdx: timezoneIdx, PolygonIdx: polygonIdx, HoleIdx: -1}
			points := ringUniquePoints(polygon.Points)
			ringPoints[ref] = points
			ringVertices[ref] = buildVertexSet(points)
			for _, point := range points {
				allVertices = append(allVertices, vertexRef{Ring: ref, Point: point})
			}

			for holeIdx, hole := range polygon.Holes {
				holeRef := ringRef{TimezoneIdx: timezoneIdx, PolygonIdx: polygonIdx, HoleIdx: holeIdx}
				holePoints := ringUniquePoints(hole.Points)
				ringPoints[holeRef] = holePoints
				ringVertices[holeRef] = buildVertexSet(holePoints)
				for _, point := range holePoints {
					allVertices = append(allVertices, vertexRef{Ring: holeRef, Point: point})
				}
			}
		}
	}

	var vertexTree rtree.RTreeG[vertexRef]
	for _, vertex := range allVertices {
		box := pointBounds(vertex.Point, maxSnapTolerance)
		vertexTree.Insert(box[0], box[1], vertex)
	}

	for ref, points := range ringPoints {
		if len(points) < 2 {
			continue
		}

		insertions := make(map[int][]insertCandidate)
		for edgeIdx := range points {
			from := points[edgeIdx]
			to := points[(edgeIdx+1)%len(points)]
			bounds := segmentBounds(from, to)
			vertexTree.Search(bounds[0], bounds[1], func(_ [2]float64, _ [2]float64, vertex vertexRef) bool {
				if vertex.Ring == ref {
					return true
				}
				key := newPointKey(vertex.Point)
				if _, ok := ringVertices[ref][key]; ok {
					return true
				}
				ok, t := pointNearSegment(vertex.Point, from, to, snapToleranceFor(vertex.Point, from, to))
				if !ok || t <= 0 || t >= 1 {
					return true
				}
				insertions[edgeIdx] = append(insertions[edgeIdx], insertCandidate{
					Point: vertex.Point,
					T:     t,
				})
				return true
			})
		}

		if len(insertions) == 0 {
			continue
		}
		if stats != nil {
			stats.SnappedRings++
		}

		rebuilt := make([]*pb.Point, 0, len(points)+len(insertions))
		seen := buildVertexSet(points)
		for edgeIdx := range points {
			rebuilt = append(rebuilt, clonePoint(points[edgeIdx]))
			candidates := dedupeInsertCandidates(insertions[edgeIdx], seen)
			slices.SortFunc(candidates, func(a, b insertCandidate) int {
				if a.T < b.T {
					return -1
				}
				if a.T > b.T {
					return 1
				}
				return 0
			})
			for _, candidate := range candidates {
				seen[newPointKey(candidate.Point)] = struct{}{}
				rebuilt = append(rebuilt, clonePoint(candidate.Point))
				if stats != nil {
					stats.SnappedInsertedVertices++
				}
			}
		}
		assignRing(input, ref, closeRing(rebuilt))
	}
}

func normalizeTimezones(input *pb.Timezones) *pb.Timezones {
	output := &pb.Timezones{
		Version: input.Version,
	}
	for _, timezone := range input.Timezones {
		newTimezone := &pb.Timezone{
			Name: timezone.Name,
		}
		for _, polygon := range timezone.Polygons {
			newPolygon := &pb.Polygon{
				Points: normalizeRing(polygon.Points),
				Holes:  make([]*pb.Polygon, 0, len(polygon.Holes)),
			}
			for _, hole := range polygon.Holes {
				newPolygon.Holes = append(newPolygon.Holes, &pb.Polygon{
					Points: normalizeRing(hole.Points),
				})
			}
			newTimezone.Polygons = append(newTimezone.Polygons, newPolygon)
		}
		output.Timezones = append(output.Timezones, newTimezone)
	}
	return output
}

func normalizeRing(points []*pb.Point) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	normalized := make([]*pb.Point, 0, len(points)+1)
	for _, point := range points {
		normalized = append(normalized, normalizePoint(point))
	}
	if !samePoint(normalized[0], normalized[len(normalized)-1]) {
		normalized = append(normalized, clonePoint(normalized[0]))
	}
	return normalized
}

func normalizePoint(point *pb.Point) *pb.Point {
	if point == nil {
		return nil
	}
	// Do NOT normalize -180 to +180 here. Keeping the original coordinate sign
	// is necessary for correct geometry: a polygon whose western boundary sits
	// at exactly -180° would otherwise have a mix of +180 and -179.xx points,
	// making it look like it spans the entire globe to area and simplification
	// routines. The -180/+180 unification is handled exclusively in newPointKey
	// and newEdgeKey for topology matching purposes.
	return &pb.Point{
		Lng: float32(point.Lng),
		Lat: float32(point.Lat),
	}
}

func normalizeLng(v float32) float32 {
	if almostEqual(v, -180) {
		return 180
	}
	return v
}

func collectRings(
	input *pb.Timezones,
) (map[ringRef]*ringData, map[edgeKey][]edgeUse) {
	rings := make(map[ringRef]*ringData)
	edgeIndex := make(map[edgeKey][]edgeUse)

	for timezoneIdx, timezone := range input.Timezones {
		for polygonIdx, polygon := range timezone.Polygons {
			addRing(rings, edgeIndex, ringRef{
				TimezoneIdx: timezoneIdx,
				PolygonIdx:  polygonIdx,
				HoleIdx:     -1,
			}, polygon.Points)
			for holeIdx, hole := range polygon.Holes {
				addRing(rings, edgeIndex, ringRef{
					TimezoneIdx: timezoneIdx,
					PolygonIdx:  polygonIdx,
					HoleIdx:     holeIdx,
				}, hole.Points)
			}
		}
	}

	return rings, edgeIndex
}

func addRing(
	rings map[ringRef]*ringData,
	edgeIndex map[edgeKey][]edgeUse,
	ref ringRef,
	points []*pb.Point,
) {
	if len(points) == 0 {
		rings[ref] = &ringData{}
		return
	}

	unique := ringUniquePoints(points)
	rings[ref] = &ringData{
		Points:      points,
		OriginalLen: len(unique),
		Edges:       make([]edgeMeta, len(unique)),
		Fixed:       make(map[int]struct{}),
	}
	for idx, point := range unique {
		next := unique[(idx+1)%len(unique)]
		from := newPointKey(point)
		to := newPointKey(next)
		keyEdge := newEdgeKey(from, to)
		edgeIndex[keyEdge] = append(edgeIndex[keyEdge], edgeUse{
			Ring:     ref,
			EdgeIdx:  idx,
			From:     from,
			To:       to,
			Reversed: edgeCanonicalOrder(from, to),
		})
	}
}

// markSharedEdges marks every edge that two or more rings use. Two rings
// along a border use its edges in opposite directions. Where polygons
// overlap on purpose, a border has more users: the border of Xinjiang with
// Kazakhstan is an edge of Asia/Urumqi, of Asia/Shanghai, which contains
// Asia/Urumqi, and of Asia/Almaty. All of them have to receive the same
// simplified chain, so the direction of a use does not matter here.
//
// An edge one ring uses twice is left unshared.
func markSharedEdges(rings map[ringRef]*ringData, edgeIndex map[edgeKey][]edgeUse) {
	groups := make(map[string]*ringGroup)
	var members []ringRef
	var key []byte
	for _, uses := range edgeIndex {
		if len(uses) < 2 {
			continue
		}
		members = members[:0]
		for _, use := range uses {
			members = append(members, use.Ring)
		}
		slices.SortFunc(members, compareRingRef)
		if len(slices.Compact(members)) != len(uses) {
			continue
		}
		key = key[:0]
		for _, ref := range members {
			key = binary.AppendVarint(key, int64(ref.TimezoneIdx))
			key = binary.AppendVarint(key, int64(ref.PolygonIdx))
			key = binary.AppendVarint(key, int64(ref.HoleIdx))
		}
		group := groups[string(key)]
		if group == nil {
			group = &ringGroup{Rings: slices.Clone(members)}
			groups[string(key)] = group
		}
		for _, use := range uses {
			rings[use.Ring].Edges[use.EdgeIdx] = edgeMeta{Shared: true, Group: group}
		}
	}
}

// vertexDegrees returns, for every vertex, the number of distinct vertices
// that an edge of any ring connects it to.
func vertexDegrees(edgeIndex map[edgeKey][]edgeUse) map[pointKey]uint8 {
	degrees := make(map[pointKey]uint8, len(edgeIndex))
	count := func(key pointKey) {
		if degrees[key] < math.MaxUint8 {
			degrees[key]++
		}
	}
	for edge := range edgeIndex {
		if edge.A == edge.B {
			continue
		}
		count(edge.A)
		count(edge.B)
	}
	return degrees
}

// markFixedVertices marks ring vertices that must not be moved during
// Douglas-Peucker simplification. A vertex is fixed when it is a node of
// the map (edges lead from it to three or more other vertices), when it is a
// transition between a shared and a non-shared edge, or when its two edges
// are shared with different rings.
//
// The number of rings at a vertex does not make it a node. Three or more
// rings can pass through a vertex along the same two edges; they form one
// group, share the chain, and the vertex stays free. TBB 2026f has 183,570
// such vertices, most of them on the border of Xinjiang, which Asia/Urumqi,
// Asia/Shanghai and the neighbouring zone all follow.
//
// Pinning the shared↔non-shared transitions (and group changes) is what
// guarantees that every decomposed segment is either entirely local or
// entirely shared by one group of rings. A segment mixing shared and local
// edges cannot be keyed in the shared-segment cache (see
// sharedSegmentCacheKey), so the two sides of a border would be simplified
// independently and drift apart, opening coverage gaps / overlaps. The cost
// is one pinned vertex per shared-chain end, which is exactly the vertex the
// border needs to stay closed.
func markFixedVertices(rings map[ringRef]*ringData, degrees map[pointKey]uint8, stats *Stats) {
	for ref, ring := range rings {
		markFixedVerticesInRing(ring, degrees)
		if stats != nil {
			stats.FixedVertices += len(ring.Fixed)
		}
		rings[ref] = ring
	}
}

// markFixedVerticesForDedup marks ring vertices that serve as segment
// boundaries for the shared-edge deduplication pass. It shares its predicate
// with markFixedVertices so the simplification and deduplication passes cut
// every ring at exactly the same vertices.
func markFixedVerticesForDedup(rings map[ringRef]*ringData, degrees map[pointKey]uint8) {
	for ref, ring := range rings {
		markFixedVerticesInRing(ring, degrees)
		rings[ref] = ring
	}
}

func markFixedVerticesInRing(ring *ringData, degrees map[pointKey]uint8) {
	unique := ringUniquePoints(ring.Points)
	if len(unique) == 0 {
		return
	}
	for idx := range unique {
		prev := ring.Edges[(idx-1+len(ring.Edges))%len(ring.Edges)]
		next := ring.Edges[idx]

		// Transition between a shared edge and a non-shared edge.
		if prev.Shared != next.Shared {
			ring.Fixed[idx] = struct{}{}
			continue
		}
		// Both adjacent edges are shared but with different rings.
		if prev.Shared && next.Shared && prev.Group != next.Group {
			ring.Fixed[idx] = struct{}{}
			continue
		}
		// Edges lead from this vertex to three or more others.
		if degrees[newPointKey(unique[idx])] > 2 {
			ring.Fixed[idx] = struct{}{}
		}
	}
}

// cleanRingRemoveZeroEdges replaces the ring's vertices listed in merged by
// their representatives and drops every vertex equal to the one before it,
// the wrap-around included. A ring nothing applies to is returned as it is,
// as is one that would be left with fewer than three vertices.
func cleanRingRemoveZeroEdges(points []*pb.Point, merged map[vertexCoord]vertexCoord) []*pb.Point {
	unique := ringUniquePoints(points)
	if len(unique) < 3 {
		return points
	}
	changed := false
	cleaned := make([]*pb.Point, 0, len(unique))
	for _, point := range unique {
		if to, ok := merged[vertexCoord{Lng: point.Lng, Lat: point.Lat}]; ok {
			point = &pb.Point{Lng: to.Lng, Lat: to.Lat}
			changed = true
		}
		if n := len(cleaned); n > 0 && cleaned[n-1].Lng == point.Lng && cleaned[n-1].Lat == point.Lat {
			changed = true
			continue
		}
		cleaned = append(cleaned, point)
	}
	for n := len(cleaned); n > 1 && cleaned[0].Lng == cleaned[n-1].Lng && cleaned[0].Lat == cleaned[n-1].Lat; n = len(cleaned) {
		cleaned = cleaned[:n-1]
		changed = true
	}
	if !changed || len(cleaned) < 3 {
		return points
	}
	return closeRing(cleaned)
}

func ringHasZeroLengthEdge(unique []*pb.Point) bool {
	for i, p := range unique {
		if samePoint(p, unique[(i+1)%len(unique)]) {
			return true
		}
	}
	return false
}

// isEntirelyShared returns true when every edge in the ring is shared with the
// same single partner ring. This identifies complete enclaves: a hole ring
// whose shape exactly matches another timezone's exterior polygon.
func isEntirelyShared(edges []edgeMeta) bool {
	if len(edges) == 0 {
		return false
	}
	if !edges[0].Shared {
		return false
	}
	group := edges[0].Group
	for _, e := range edges[1:] {
		if !e.Shared || e.Group != group {
			return false
		}
	}
	return true
}

// findCanonicalStart returns the index of the lexicographically smallest point
// (by Lng then Lat). Using this as the rotation origin ensures that two partner
// rings sharing all their edges, traversing in opposite directions, both
// independently rotate to the same start vertex, making their open-path
// signatures consistent for the shared segment cache.
func findCanonicalStart(points []*pb.Point) int {
	best := 0
	for i, p := range points {
		b := points[best]
		if p.Lng < b.Lng || (p.Lng == b.Lng && p.Lat < b.Lat) {
			best = i
		}
	}
	return best
}

// segmentFunc maps one open path of a ring — its source vertices between two
// consecutive fixed vertices, or the whole ring opened at one vertex — and
// the metadata of its edges to the output vertices for that path. The first
// and last vertex are preserved.
type segmentFunc func(segment []*pb.Point, edges []edgeMeta) []*pb.Point

func simplifyRing(ring *ringData, epsilon float64, vertices *vertexGrid, sharedCache map[sharedSegmentKey][]*pb.Point, stats *Stats) []*pb.Point {
	return walkRingSegments(ring, stats, func(segment []*pb.Point, edges []edgeMeta) []*pb.Point {
		return simplifySegment(segment, edges, epsilon, vertices, sharedCache, stats)
	})
}

// walkRingSegments splits a ring at its fixed vertices exactly as the
// simplifier does, applies fn to every open path and reassembles the closed
// ring. Rings with at most 3 unique points are returned as they are. The
// same decomposition is what keys the shared-segment cache, so a caller
// pinning a ring's chains sees the keys its partners will look up.
func walkRingSegments(ring *ringData, stats *Stats, fn segmentFunc) []*pb.Point {
	points := ring.Points
	fixed := ring.Fixed
	if len(points) == 0 {
		return nil
	}
	unique := ringUniquePoints(points)
	if len(unique) <= 3 {
		return cloneRing(points)
	}

	fixedIndices := make([]int, 0, len(fixed))
	for idx := range fixed {
		if idx >= 0 && idx < len(unique) {
			fixedIndices = append(fixedIndices, idx)
		}
	}
	slices.Sort(fixedIndices)
	if stats != nil {
		switch len(fixedIndices) {
		case 0:
			stats.RingsNoFixed++
		case 1:
			stats.RingsOneFixed++
		default:
			stats.RingsMultiFixed++
		}
	}

	switch len(fixedIndices) {
	case 0:
		start := 0
		if isEntirelyShared(ring.Edges) {
			// The entire ring boundary is shared with one partner ring (classic
			// enclave: a hole in an outer timezone whose shape matches the inner
			// timezone's exterior). Rotate to the lexicographically smallest
			// vertex so both this ring and its partner independently arrive at
			// the same canonical open-path representation, enabling the shared
			// segment cache to produce identical simplification results.
			start = findCanonicalStart(unique)
		}
		return closeRing(fn(openRingPath(unique, start), rotateEdges(ring.Edges, start)))
	case 1:
		start := fixedIndices[0]
		return closeRing(fn(openRingPath(unique, start), rotateEdges(ring.Edges, start)))
	default:
		start := fixedIndices[0]
		rotated := rotatePoints(unique, start)
		rotatedEdges := rotateEdges(ring.Edges, start)
		adjusted := make([]int, 0, len(fixedIndices))
		for _, idx := range fixedIndices {
			if idx < start {
				adjusted = append(adjusted, idx+len(unique)-start)
				continue
			}
			adjusted = append(adjusted, idx-start)
		}
		slices.Sort(adjusted)
		return walkFixedSegments(rotated, rotatedEdges, adjusted, fn)
	}
}

// openRingPath rotates the unique vertices of a ring to start and closes the
// path by repeating the start vertex.
func openRingPath(unique []*pb.Point, start int) []*pb.Point {
	rotated := rotatePoints(unique, start)
	openPath := make([]*pb.Point, 0, len(rotated)+1)
	openPath = append(openPath, rotated...)
	openPath = append(openPath, clonePoint(rotated[0]))
	return openPath
}

func walkFixedSegments(
	points []*pb.Point,
	edges []edgeMeta,
	fixed []int,
	fn segmentFunc,
) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	assembled := make([]*pb.Point, 0, len(points)+1)
	for idx := range fixed {
		start := fixed[idx]
		end := fixed[(idx+1)%len(fixed)]
		if idx == len(fixed)-1 {
			end += len(points)
		}
		segment := make([]*pb.Point, 0, end-start+1)
		for cursor := start; cursor <= end; cursor++ {
			segment = append(segment, clonePoint(points[cursor%len(points)]))
		}
		segmentEdges := make([]edgeMeta, 0, end-start)
		for cursor := start; cursor < end; cursor++ {
			segmentEdges = append(segmentEdges, edges[cursor%len(edges)])
		}
		reduced := fn(segment, segmentEdges)
		if idx < len(fixed)-1 {
			reduced = reduced[:len(reduced)-1]
		}
		assembled = append(assembled, reduced...)
	}
	return closeRing(assembled)
}

func simplifySegment(
	segment []*pb.Point,
	segmentEdges []edgeMeta,
	epsilon float64,
	vertices *vertexGrid,
	sharedCache map[sharedSegmentKey][]*pb.Point,
	stats *Stats,
) []*pb.Point {
	key, reversed, ok := sharedSegmentCacheKey(segment, segmentEdges)
	if !ok {
		return reduceSegment(segment, epsilon, vertices, false, stats)
	}

	if cached, exists := sharedCache[key]; exists {
		if stats != nil {
			stats.SharedCacheHits++
			recordSegmentStats(stats, len(segment), len(cached), true)
		}
		if reversed {
			return reverseOpenPath(cached)
		}
		return clonePoints(cached)
	}
	if stats != nil {
		stats.SharedCacheMisses++
	}

	reduced := reduceSegment(segment, epsilon, vertices, true, stats)
	if reversed {
		sharedCache[key] = reverseOpenPath(reduced)
		return reduced
	}
	sharedCache[key] = clonePoints(reduced)
	return reduced
}

func sharedSegmentCacheKey(
	segment []*pb.Point,
	segmentEdges []edgeMeta,
) (sharedSegmentKey, bool, bool) {
	if len(segment) < 2 || len(segmentEdges) == 0 {
		return sharedSegmentKey{}, false, false
	}
	group := segmentEdges[0].Group
	for _, edge := range segmentEdges {
		if !edge.Shared || edge.Group != group {
			return sharedSegmentKey{}, false, false
		}
	}

	forward := segmentSignature(segment)
	reversedPoints := reverseOpenPath(segment)
	reverse := segmentSignature(reversedPoints)
	if reverse < forward {
		return sharedSegmentKey{Signature: reverse}, true, true
	}
	return sharedSegmentKey{Signature: forward}, false, true
}

// reduceSegment simplifies one open path and records its stats. Paths too
// short to simplify (minSimplifyPoints) and paths below the resolution the
// epsilon targets (belowResolutionFactor) are passed through unchanged.
func reduceSegment(segment []*pb.Point, epsilon float64, vertices *vertexGrid, shared bool, stats *Stats) []*pb.Point {
	switch {
	case len(segment) <= minSimplifyPoints:
		if stats != nil {
			stats.SegmentsSkippedShort++
		}
		recordSegmentStats(stats, len(segment), len(segment), shared)
		return clonePoints(segment)
	case segmentBelowResolution(segment, epsilon):
		if stats != nil {
			stats.SegmentsSkippedSmall++
		}
		recordSegmentStats(stats, len(segment), len(segment), shared)
		return clonePoints(segment)
	}
	reduced := simplifyOpenPath(segment, epsilon, vertices, stats)
	recordSegmentStats(stats, len(segment), len(reduced), shared)
	return reduced
}

// segmentBelowResolution reports whether the path's bounding box is at most
// belowResolutionFactor epsilons in both axes.
func segmentBelowResolution(segment []*pb.Point, epsilon float64) bool {
	limit := belowResolutionFactor * epsilon
	b := ringBound(segment)
	return b.Max[0]-b.Min[0] <= limit && b.Max[1]-b.Min[1] <= limit
}

func recordSegmentStats(stats *Stats, inputPoints, outputPoints int, shared bool) {
	if stats == nil {
		return
	}
	stats.Segments++
	stats.SegmentInputPoints += inputPoints
	stats.SegmentOutputPoints += outputPoints
	if shared {
		stats.SharedSegments++
	}
	switch {
	case inputPoints <= 10:
		stats.SegmentPointsLE10++
	case inputPoints <= 25:
		stats.SegmentPointsLE25++
	case inputPoints <= 50:
		stats.SegmentPointsLE50++
	case inputPoints <= 100:
		stats.SegmentPointsLE100++
	default:
		stats.SegmentPointsGT100++
	}
}

func percent(numerator, denominator int) float64 {
	if denominator == 0 {
		return 0
	}
	return 100 * float64(numerator) / float64(denominator)
}

func assignRing(output *pb.Timezones, ref ringRef, points []*pb.Point) {
	if ref.HoleIdx == -1 {
		output.Timezones[ref.TimezoneIdx].Polygons[ref.PolygonIdx].Points = points
		return
	}
	output.Timezones[ref.TimezoneIdx].Polygons[ref.PolygonIdx].Holes[ref.HoleIdx].Points = points
}

func ringUniquePoints(points []*pb.Point) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	if len(points) == 1 {
		return []*pb.Point{clonePoint(points[0])}
	}
	unique := clonePoints(points)
	if samePoint(unique[0], unique[len(unique)-1]) {
		return unique[:len(unique)-1]
	}
	return unique
}

func closeRing(points []*pb.Point) []*pb.Point {
	if len(points) == 0 {
		return nil
	}
	if !samePoint(points[0], points[len(points)-1]) {
		points = append(points, clonePoint(points[0]))
	}
	if len(points) <= 4 {
		return cloneRing(points)
	}
	unique := ringUniquePoints(points)
	if len(unique) < 3 {
		return cloneRing(points)
	}
	return points
}

func rotatePoints(points []*pb.Point, start int) []*pb.Point {
	rotated := make([]*pb.Point, 0, len(points))
	for idx := 0; idx < len(points); idx++ {
		rotated = append(rotated, clonePoint(points[(start+idx)%len(points)]))
	}
	return rotated
}

func rotateEdges(edges []edgeMeta, start int) []edgeMeta {
	rotated := make([]edgeMeta, 0, len(edges))
	for idx := 0; idx < len(edges); idx++ {
		rotated = append(rotated, edges[(start+idx)%len(edges)])
	}
	return rotated
}

func reverseOpenPath(points []*pb.Point) []*pb.Point {
	reversed := make([]*pb.Point, 0, len(points))
	for idx := len(points) - 1; idx >= 0; idx-- {
		reversed = append(reversed, clonePoint(points[idx]))
	}
	return reversed
}

func segmentSignature(points []*pb.Point) string {
	hasher := fnv.New64a()
	buf := make([]byte, 0, len(points)*24)
	for _, point := range points {
		buf = strconv.AppendFloat(buf, float64(point.Lng), 'f', -1, 32)
		buf = append(buf, ',')
		buf = strconv.AppendFloat(buf, float64(point.Lat), 'f', -1, 32)
		buf = append(buf, ';')
	}
	_, _ = hasher.Write(buf)
	return strconv.FormatUint(hasher.Sum64(), 16)
}

func buildVertexSet(points []*pb.Point) map[pointKey]struct{} {
	out := make(map[pointKey]struct{}, len(points))
	for _, point := range points {
		out[newPointKey(point)] = struct{}{}
	}
	return out
}

func dedupeInsertCandidates(
	candidates []insertCandidate,
	existing map[pointKey]struct{},
) []insertCandidate {
	if len(candidates) == 0 {
		return nil
	}
	out := make([]insertCandidate, 0, len(candidates))
	local := make(map[pointKey]struct{}, len(candidates))
	for _, candidate := range candidates {
		key := newPointKey(candidate.Point)
		if _, ok := existing[key]; ok {
			continue
		}
		if _, ok := local[key]; ok {
			continue
		}
		local[key] = struct{}{}
		out = append(out, candidate)
	}
	return out
}

func newPointKey(point *pb.Point) pointKey {
	return pointKey{
		Lng: normalizeLng(float32(point.Lng)),
		Lat: float32(point.Lat),
	}
}

func newEdgeKey(a, b pointKey) edgeKey {
	if edgeCanonicalOrder(a, b) {
		return edgeKey{A: b, B: a}
	}
	return edgeKey{A: a, B: b}
}

func edgeCanonicalOrder(a, b pointKey) bool {
	if a.Lng != b.Lng {
		return a.Lng > b.Lng
	}
	return a.Lat > b.Lat
}

func samePoint(a, b *pb.Point) bool {
	if a == nil || b == nil {
		return a == b
	}
	return almostEqual(float32(a.Lng), float32(b.Lng)) && almostEqual(float32(a.Lat), float32(b.Lat))
}

func almostEqual(a, b float32) bool {
	return math.Abs(float64(a-b)) < 1e-6
}

func pointOnSegment(point, from, to *pb.Point) (bool, float64) {
	return pointNearSegment(point, from, to, snapTolerance)
}

// float32Spacing returns the distance from |v| to the next larger float32.
func float32Spacing(v float32) float64 {
	a := float32(math.Abs(float64(v)))
	return float64(math.Nextafter32(a, float32(math.Inf(1))) - a)
}

// snapToleranceFor returns how far point may sit from the edge from→to and
// still count as lying on it: the tolerance of the source grid plus the
// float32 rounding of the three points, which grows with their magnitude
// (the spacing is 1.2e-7 degrees at 1 degree and 1.5e-5 beyond 128).
func snapToleranceFor(point, from, to *pb.Point) float64 {
	spacing := 0.0
	for _, p := range [...]*pb.Point{point, from, to} {
		spacing = max(spacing, float32Spacing(float32(p.Lng)), float32Spacing(float32(p.Lat)))
	}
	return snapTolerance + snapSpacingFactor*spacing
}

// pointNearSegment reports whether point is within tolerance of the segment
// from→to, and the position of its projection along the segment (0 at from,
// 1 at to).
func pointNearSegment(point, from, to *pb.Point, tolerance float64) (bool, float64) {
	px := float64(point.Lng)
	py := float64(point.Lat)
	ax := float64(from.Lng)
	ay := float64(from.Lat)
	bx := float64(to.Lng)
	by := float64(to.Lat)

	dx := bx - ax
	dy := by - ay
	segLen2 := dx*dx + dy*dy
	if segLen2 == 0 {
		return false, 0
	}

	t := ((px-ax)*dx + (py-ay)*dy) / segLen2
	if t < -tolerance || t > 1+tolerance {
		return false, t
	}
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}

	projX := ax + t*dx
	projY := ay + t*dy
	dist2 := (projX-px)*(projX-px) + (projY-py)*(projY-py)
	if dist2 > tolerance*tolerance {
		return false, t
	}
	return true, t
}

func pointBounds(point *pb.Point, margin float64) [2][2]float64 {
	x := float64(point.Lng)
	y := float64(point.Lat)
	return [2][2]float64{{x - margin, y - margin}, {x + margin, y + margin}}
}

func segmentBounds(from, to *pb.Point) [2][2]float64 {
	minX := math.Min(float64(from.Lng), float64(to.Lng))
	minY := math.Min(float64(from.Lat), float64(to.Lat))
	maxX := math.Max(float64(from.Lng), float64(to.Lng))
	maxY := math.Max(float64(from.Lat), float64(to.Lat))
	return [2][2]float64{{minX, minY}, {maxX, maxY}}
}

func cloneRing(points []*pb.Point) []*pb.Point {
	return clonePoints(points)
}

func clonePoints(points []*pb.Point) []*pb.Point {
	cloned := make([]*pb.Point, 0, len(points))
	for _, point := range points {
		cloned = append(cloned, clonePoint(point))
	}
	return cloned
}

func clonePoint(point *pb.Point) *pb.Point {
	if point == nil {
		return nil
	}
	return &pb.Point{
		Lng: point.Lng,
		Lat: point.Lat,
	}
}
