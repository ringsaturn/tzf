# internal/topology

Topology-aware polygon simplification for timezone boundary data.

## Overview

Standard Douglas-Peucker simplification treats each polygon independently. When
two adjacent timezone polygons share a boundary, simplifying them separately
produces slightly different results for that boundary — creating gaps or overlaps
between zones. This package solves that by identifying shared boundaries before
simplification and ensuring both sides use the same simplified result.

## How it works

### 1. Coordinate normalisation

All coordinates are cast to `float32` to match the pipeline model storage format.
Longitude −180° and +180° represent the same antimeridian line; the
`newPointKey` / `newEdgeKey` functions unify them for topology matching **only**
— the actual ring coordinates are never modified, which prevents antimeridian-
adjacent polygons from getting mixed-sign longitude coordinates that would
confuse area and winding calculations.

### 2. Vertex snapping

`snapVertices` detects T-junctions: cases where a vertex of one ring lies
on an edge of another ring but is not yet a vertex there. It inserts
the missing vertex so that subsequent edge-hash matching can recognise the
shared boundary. An R-Tree spatial index limits the search to nearby vertices.
Only one snapping pass is performed; the source data is expected to be nearly
aligned already.

"On an edge" is judged at the precision the coordinates are stored at
(`snapToleranceFor`): 1e-6°, the grid upstream rounds to, plus 1.5 times the
float32 spacing at the coordinates involved. The spacing is 1.5e-5° beyond
128° of longitude, so a fixed 1e-6° tolerance misses junction vertices there
and leaves a sliver that is uncovered or covered twice (TBB 2026f: 97
vertices inserted with the fixed tolerance, 221 with this one).

Before snapping results are indexed, `removeZeroLengthEdges` drops edges
between adjacent vertices that are the same point within 1e-6°. Which vertex
of such a pair is kept is decided once for all rings
(`nearDuplicateVertices`), so the two rings along a border keep the same
one and the border stays shared.

### 3. Shared edge detection

`collectRings` decomposes every ring into directed edges and builds the edge
index: each canonical edge key (endpoint pair sorted by coordinate) maps to
every use of that edge by a ring.

`markSharedEdges` then marks every edge that two or more different rings use
as *shared*, in whichever direction each ring traverses it, and records the
group of rings that use it (`ringGroup`). Two neighbouring zones use the
edges of their border in opposite directions. Where polygons overlap on
purpose a border has more users: the border of Xinjiang with Kazakhstan is
an edge of Asia/Urumqi, of Asia/Shanghai, which contains Asia/Urumqi, and of
Asia/Almaty. TBB 2026f has 61,224 edges with three or four users. An edge
that one ring uses twice is left unshared.

### 4. Fixed vertex marking

`markFixedVertices` identifies vertices that must not move during
simplification:

| Condition | Meaning |
|---|---|
| `prev.Shared != next.Shared` | Transition between shared and non-shared edges: the end of a chain. |
| Both shared, different groups | The set of rings that use the border changes here. |
| `degrees[v] > 2` | Edges lead from the vertex to three or more other vertices: a node of the map. |

A vertex inside a shared chain (both of its edges are shared by the same
group of rings) stays free, whatever the size of the group. Fixing it would
cut the chain into single edges and leave Douglas-Peucker nothing to remove.
The number of rings at a vertex is no criterion for that reason: along a
border that three rings follow, every vertex has three rings. TBB 2026f has
183,570 such vertices, most of them on the border of Xinjiang.

Two rings that meet in one point without sharing an edge make that point a
node (8 ring vertices on TBB 2026f). The simplification path has one more
check (`pinTouchingVertices`) for a vertex that is no node and still shares
its coordinates with a ring vertex outside its chain, which happens where a
ring runs along one of its own edges a second time. TBB 2026f has none.

### 5. Simplification

`simplifyRing` splits each ring at its fixed vertices into segments and
simplifies each segment:

- **No fixed vertices** — the whole ring is simplified as one closed path.
- **One fixed vertex** — the ring is rotated so the fixed vertex is first,
  then simplified as one open path.
- **Multiple fixed vertices** — the ring is split into segments between
  consecutive fixed vertices. Each segment is passed to `simplifySegment`.

`simplifySegment` checks whether a segment is fully shared (all edges belong
to the same group of rings). If so, a canonical key is computed from the
segment coordinates and looked up in `sharedCache`. The first ring to process
the segment stores the result; the other rings of the group retrieve it and
reverse the point order if necessary. This guarantees that every ring along
a shared boundary uses identical simplified coordinates.

#### Topological consistency

Douglas-Peucker accepts the chord between the two ends of a stretch of a
path when every vertex in between is within epsilon of the chord. That test
uses one path only. A chord can therefore end up beyond a neighbouring
border or beyond another part of the same ring; the two lines then cross,
and between the crossings an area that two polygons covered is covered by
neither, or a ring intersects itself.

`simplifyOpenPath` (`consistent.go`) adds a test to the stopping condition,
after [Saalfeld (1999)](#references): a chord within epsilon is accepted only
if the closed region between the stretch and the chord contains no vertex of
the source data other than the vertices of the stretch itself
(`chordBlocked`). A rejected chord is
split at its furthest vertex, the same step Douglas-Peucker takes for a
chord out of tolerance. The test runs against the source vertices, so the
result does not depend on the order in which paths are simplified and both
rings of a shared chain still get one cached result. Vertices are looked up
in a grid of latitude rows (`vertexGrid`), and the inside test uses exact
orientation predicates (`internal/robust`), because a vertex on a meridian
border lies exactly on the chord of a path along that meridian.

With this test the simplified borders cross only where the source borders
cross, and every face of the source keeps its neighbours and the number of
polygons covering it. Measured on TBB 2026f at `epsilon = 0.001`, both runs
on the same prepared source:

| | Plain Douglas-Peucker | With the consistency test |
|---|---|---|
| Output points | 965,881 | 966,460 |
| Chords rejected | 0 | 550 |
| Crossing edge pairs in the output | 129 | 0 |
| Uncovered regions (`checkcoverage`) | 17, 36,076 m² in total | 0 |
| Rings restored to source | 64 | 54 |

#### Differences from Saalfeld (1999)

The paper assumes input that has been topologically edited and is free of
inconsistencies, so that the nearest external point is some distance δ > 0
from every line, and it assumes no ties among the candidate vertices. The
timezone polygons come with no such guarantee.
[timezone-boundary-builder](https://github.com/evansiroky/timezone-boundary-builder)
assembles them from OpenStreetMap boundaries, one closed ring per zone and
hole, and the pipeline model stores them as float32. The table lists what
the simplifier receives on TBB 2026f and how each case is handled.

| Property of the data | TBB 2026f | Handling |
|---|---|---|
| Every border is stored in both neighbouring rings | 8,293,004 ring vertices at 4,138,840 distinct coordinates | Shared chains are found by edge hash and simplified once. The test excludes the vertices of a stretch by coordinate and uses source vertices only, so both rings get the same answer. |
| A vertex lies on a neighbour's edge without being a vertex there | 221 vertices | Inserted before the analysis (`snapVertices`), with a tolerance that follows the float32 spacing. |
| Adjacent vertices are the same point within 1e-6° | not counted | Merged with one choice for all rings (`nearDuplicateVertices`). |
| Areas no polygon covers, in the float32 data before snapping | 90 regions, 533,895 m² in total | None remain after the two steps above. |
| A border is stored in three or four rings, where one zone lies inside another along their border with a third | 61,224 edges, 183,570 ring vertices | The rings form one group. The chain is simplified once for all of them and stored once. |
| Rings meet in one point without sharing an edge | 8 ring vertices | Fixed as nodes: edges lead from such a point to four other vertices (`markFixedVertices`). |
| Polygons overlap on purpose | 49 regions; upstream lists 26 zone pairs in `expectedZoneOverlaps.json` | The two borders are separate lines, in places a few metres apart, which is closer than epsilon. Each is tested against the source vertices of the other. |
| Edges cross | 2 pairs | Left as they are. Simplification adds no crossing. |
| A vertex lies exactly on a neighbour's straight border (the meridians that bound the ocean zones) | not counted | A vertex on the chord counts as a conflict, and the predicates are exact. |
| Features are smaller than epsilon (building outlines used as enclaves) | 127 segments left unsimplified, 54 rings restored to source | `belowResolutionFactor` and the fallbacks below. A restored ring is the source ring, which the chords of the other rings were tested against. |

The test itself differs from the paper as follows.

| Aspect | Paper | This package |
|---|---|---|
| Side of a point | Parity of ray crossings with the sub-polyline and its chord | Winding number; any nonzero value is a conflict, and so is a point on the chord or on the sub-polyline. Every chord the paper's test rejects is rejected. |
| Reference points | Point features and vertices of other lines inside the convex hull of the sub-polyline | Source vertices of all rings inside the bounding box of the stretch and within epsilon of the chord |
| Lines simplified | One polyline among its neighbours | Every ring, each tested against the source vertices of the others |
| Order of work | Douglas-Peucker first, then refinement of the edges in conflict | The test is part of the stopping condition. The recursion tree is the same, because the next vertex is always the furthest one. |
| Data structures | Dynamic convex hull (Hershberger and Snoeyink 1992); parities updated per inserted vertex | Vertex grid in latitude rows; the inside test is computed again for every chord within epsilon |
| Ties | Excluded by assumption | When every vertex of a rejected stretch is on the chord, the stretch is split at its middle vertex. |
| Guarantee | A topologically correct result from a correct input | Relative to the source: no crossing is added, and every face keeps the number of polygons covering it. |

`reducetzpb` takes 16.1 s on TBB 2026f with the test and the snapping changes,
13.9 s before them (Apple M3 Max, one run each).

The argument for the guarantee is in the header comment of `consistent.go`.
It does not cover the step after simplification, the rounding of coordinates
to the 1e-5 grid of the `.tzb`. [`checkcoverage`](#checking-the-result) runs
on the built files for that reason.

Segments shorter than `minSimplifyPoints = 4` are passed through unchanged,
and so are segments below the resolution epsilon targets: a bounding box at
most `belowResolutionFactor = 4` epsilons wide and tall. Douglas-Peucker
would fold such a feature onto its chord, and a ring made of such segments
collapses while the holes inside it fall back and escape (a 230 m polygon
with 22 building holes in TBB 2026d). The guard is per segment, so both
sides of a shared border keep the same vertices. The factor was swept on
2026c/2026d: fallbacks and re-simplified partners bottom out between 3
and 4; beyond 4 retained points and file size grow again for no gain.

A simplified ring is restored to its baseline geometry when it collapses to
fewer than 3 unique points, gains a zero-length edge, or self-intersects.
Rings are simplified independently, so a polygon-level check
(`escapedHoleRings`) also restores any exterior whose bounding box no longer
contains all of its holes — the case of a tiny exterior collapsing around
building-sized holes that themselves fell back — and any hole still outside
the restored exterior. The `.tzb` encoder rejects such polygons.

With the consistency test an exterior cannot pass over the vertices of its
holes, and `escapedHoleRings` found nothing on TBB 2026f. It remains as a
check on the result; its tests run plain Douglas-Peucker
(`simplifyTimezones` with `consistent` false) to reach it. The
self-intersection check compares with a tolerance of 1e-6 and still restores
rings whose short edges come within that tolerance of each other.

Restoring one ring alone would break the shared borders the cache keeps
identical, so a restored ring pins its shared chains in `sharedCache` to
their source vertices (`pinSourceSegments`) and its partner rings are
simplified again; they pick the pinned chains up and keep their other
chains unchanged. A re-simplified partner may fail in turn, so the loop
repeats until no ring is restored — every ring is restored at most once.
Rings are visited in index order, which makes the first writer of each
shared chain, and with it the output, deterministic.

### 6. Winding normalisation

After simplification, `normalizeWindings` enforces the GeoJSON convention:
exterior rings are counter-clockwise, holes are clockwise.

### 7. Validation

`Validate` / `ValidateWithOptions` checks the output for:

- Rings with fewer than 4 points or fewer than 3 unique points
- Open rings (first and last point not equal)
- Rings with degenerate area (below `minRingArea = 1e-12`)
- Incorrect winding direction
- Shared edges appearing in the same direction in two different rings
  (disabled in `ReductionValidateOptions` to allow intentional overlaps in
  disputed-territory data)

`MustValidateForReduction` panics on any violation and is called automatically
by `reduce.DoTopologyAwareWithStats`.

## Entry points

```go
// Simplify and return the result.
output := topology.Do(input, epsilon)

// Simplify and return detailed statistics.
output, stats := topology.DoWithStats(input, epsilon)

// Validate output geometry.
if err := topology.Validate(output); err != nil { ... }
```

`Stats.String()` returns a multi-line summary suitable for logging:

```
topology_rings: total=2148 no_fixed=1527 one_fixed=4 multi_fixed=613 fallback=54 hole_escape=0 resimplified=37
topology_points: input=8293004 snapped_inserted=221 fallback_points=8736 fixed_vertices=3666 touch_vertices=0 chords_rejected=550
topology_segments: total=5189 shared=5012(96.59%) skipped_short=392(7.55%) skipped_small=127(2.45%) ...
topology_segment_points: input=8298181 output=959267 reduction=88.44%
topology_segment_length_buckets: le10=991 le25=376 le50=378 le100=497 gt100=2947
```

The sample is TBB 2026f at `epsilon = 0.001`.

## Checking the result

`internal/coverage` computes, from the polygon edges, every region that no
polygon covers and every region that several cover, each as a polygon with
its area and the zones found there. `cmd/checkcoverage` runs it on any
pipeline file (`Timezones`, `TopoTimezones`, `CompressedTopoTimezones` gob,
or a `.tzb` on its integer grid) and exits with status 1 when the uncovered
area exceeds `-max-gap-area` (default 0). With `-geojson regions.geojson` it
also writes the regions as a GeoJSON FeatureCollection, one Polygon per
region with the properties `kind` (`gap` or `overlap`), `layers`, `zones`,
`area_m2` and `at`. `scripts/build-tzf-dist-dev.sh` runs the check on the
built `lite.tzb` and `full.tzb`.

```
$ go run ./cmd/checkcoverage lite.tzb
coverage: edges=964240 unpaired=13092 gaps=0 (0 m²) overlaps=47 (1.67622e+12 m²)
```

The overlaps are the areas upstream assigns to two zones on purpose
(`expectedZoneOverlaps.json`), such as Asia/Shanghai and Asia/Urumqi.

`scripts/backtest.sh` (`make backtest`) builds the most recent upstream
releases, each in its own directory, and applies the coverage gate and the
`embedcompare` parity harness to each. The `backtest` workflow runs it as one
job per release on pull requests and pushes that change the pipeline. Results
at `epsilon = 0.001`, one run per release:

| TBB | Chords rejected | Rings restored to source | Uncovered regions in `lite.tzb` | Uncovered regions in `full.tzb` |
|---|---|---|---|---|
| 2026f | 550 | 54 | 0 | 0 |
| 2026e | 552 | 56 | 0 | 0 |
| 2026d | 550 | 56 | 0 | 0 |
| 2026c | 547 | 54 | 0 | 0 |
| 2026b | 555 | 54 | 0 | 0 |

## References

- Alan Saalfeld (1999). Topologically Consistent Line Simplification with the
  Douglas-Peucker Algorithm. *Cartography and Geographic Information Science*
  26(1), 7–18. <https://doi.org/10.1559/152304099782424901>

## Known limitations

- **Short segments** — ~97% of segments in the global dataset have ≤ 4 points
  and are passed through without simplification. These are mostly short
  coastline edges and small island boundaries that cannot be reduced further at
  `epsilon = 0.001` without losing geographic fidelity.
- **Fallback rings** — rings that collapse to fewer than 3 unique points after
  simplification fall back to their original geometry (54 rings on TBB 2026f,
  including those restored by the other checks). These are typically very
  small island polygons.
- **Antimeridian shared-chain cache misses** — edges crossing the antimeridian
  have coordinates at −180° on one side and +180° on the other, so they
  generate different segment signatures and skip the shared cache. Both sides
  are still simplified independently with the same epsilon and produce
  consistent results for straight antimeridian edges.
