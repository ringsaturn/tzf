# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

TZF is a high-performance timezone finder library for Go that determines the timezone for given latitude and longitude coordinates. The project is designed for geospatial services like weather forecast APIs where fast timezone lookups are critical.

## Repository Layout (single module)

`go.mod` at the repo root declares `github.com/ringsaturn/tzf/v2` — the major
version bump happens in place, with no `v2/` directory (maintainer decision
2026-08-28; the v1 line lives on its own branch and tags). One module holds
both the runtime and the pipeline:

- Public API: the root package (five constructors + `F`/`GeoJSONer`) and
  `x/` (experimental, exempt from semver). Nothing else is exported.
- Runtime internals: `internal/{embedbin,geom,inplace,tzerr}`.
- Pipeline (all internal — the v1-era public packages `reduce`, `preindex`,
  `convert.Do` are now `internal/{reduce,preindex,convert}`; external users
  drive the pipeline through the CLIs): `internal/model` (native mirrors of
  the retired tzf.v1 schema + gob codec), `internal/{topology,gridindex,
  polyline,polyf,preindexexclude,borderchange,maps}`, `internal/coverage`
  (exact gap/overlap analysis of a polygon set) and `internal/robust`
  (exact orientation predicate), `internal/embedenc`
  (embedbin encoder + `Verify`/`VerifyM`), `internal/pbref` (reference
  finders for parity), `internal/parity` (source-parity tests, env-gated).
- CLIs: `cmd/` (user-facing `tzf`, `full-demo`, `debug` and the pipeline
  stages `geojson2tzpb` … `topo2embed`, `tzb2tzm`, `checkcoverage`), harnesses under
  `internal/cmd/` (`embedcompare`, `bench-memory`, …).

There is **no protobuf and no pb parser anywhere**; pipeline intermediates
are gob (`internal/model`, `TZFGOB1\n` magic) and **never distributed** —
`tzf-dist` ships only `.tzb`/`.tzm`. The `internal/embedbin` ↔
`internal/embedenc` seam is `internal/embedbin/encseam.go` (exported for the
encoder package, still module-internal).

**Bootstrap**: the runtime embeds come from the published
`github.com/ringsaturn/tzf-dist` module (first v2 release
`v0.0.2026-c-tzb1`; v2.1.0 requires `v0.0.2026-c-tzb2`, the same 2026c data
at 64-point chunks), so `go test ./...` works from a plain clone. The
pipeline and parity tooling still need the sibling `../tzf-dist` checkout:
`./scripts/build-tzf-dist-dev.sh` downloads the upstream raw GeoJSON, runs
the full pipeline (gob intermediates stay in gitignored `tmp/tzf-dist-dev`
as parity fixtures for `make parity` and the env-gated parity tests), and
installs the three artifacts over the placeholders in `../tzf-dist` for
tzf-dist's own embed tests — as uncommitted worktree state only: real data
is never committed on tzf-dist main (it ships via tags on the data
branch); restore the placeholders with
`git -C ../tzf-dist checkout -- lite.tzb lite.tzm full.tzb` when done. CI
checks both repos out side by side for the same reason.

## Development Commands

```bash
make fmt          # gofmt
make test         # golangci-lint + go test -race (parity env wired to tmp/tzf-dist-dev)
make bench        # query benchmarks over the embedded artifacts
make bench-memory # retained-heap per finder
make parity       # full embedcompare gate (deep E+M verify + dense + boundary)
make backtest     # pipeline + coverage gate + parity on the 5 most recent upstream releases
```

`make backtest` (`scripts/backtest.sh`, `VERSIONS="2026f 2026d"` names the
releases) builds each release in `tmp/backtest/<version>` through
`build-tzf-dist-dev.sh` with `WORK_DIR`/`DIST_DIR` overridden, so it touches
neither `tmp/tzf-dist-dev` nor `../tzf-dist`. The `backtest` workflow runs
the same script as one job per release on pull requests and pushes that
change `cmd/`, `internal/` or the two scripts. Run it after any change to
`internal/topology`, `internal/reduce` or another pipeline stage: the
default build covers one release only.

Run a single test:
```bash
go test -v -run TestName ./
TZF_PARITY_TOPO=... TZF_PARITY_PREINDEX=... go test -v -run TestName ./internal/parity/
```

Key tools required: `golangci-lint`.

### Releases

A release is an annotated tag on `main`; the Go module proxy serves the
version from the tag:

```bash
git tag -a v2.3.2 -m "v2.3.2: <what the release changes>"
git push origin v2.3.2
```

The `release` workflow then creates the GitHub Release through
`scripts/github-release.sh`. The notes are the tag message followed by
GitHub's generated list of pull requests merged since the previous tag. A tag
with a suffix (`v2.4.0-beta.1`) becomes a pre-release, and only the highest
stable version is marked "Latest". A pushed tag runs the workflow file of the
tagged commit, so for a tag on a commit without it (the v1 branch) run the
workflow by hand from `main` with the tag as input.
`DRY_RUN=1 scripts/github-release.sh <tag>` prints the notes and creates
nothing.

## v2 Public Surface

Exactly five constructors, all returning `F`; no `Option`, no exported
concrete finder types (spec §2):

| Constructor | Mechanism | Memory | Query |
|---|---|---|---|
| `NewDefaultFinder()` | lite `.tzm` memory image: FUZZY fast path + in-place polygon view aliasing the embedded bytes | ~10MB heap + rodata | ~300ns |
| `NewEmbeddedFinder()` | lite `.tzb` queried in place | ~30KB heap | p50 ~0.33µs, ~1.2µs PIP |
| `NewFullFinder()` | full `.tzb` expanded + FUZZY fast path | ~145MB | ~300ns |
| `NewFinderFromTZB(data)` | always expanded (+FUZZY fast path when present); data released | | |
| `NewFinderFromTZM(data)` | always aliases in place (+FUZZY when present); data retained | | |

- `GetTimezoneName` is fuzzy-first when the file carries FUZZY;
  `GetTimezoneNames` is polygon-only in every finder (the polygon-exact
  escape hatch).
- In-place queries over caller-owned bytes: wrap in `bytes.NewReader` and use
  `x.NewFinderFromTZBReaderAt` (the `x` package is exempt from the semver
  promise — a minor bump may break it).
- `GeoJSONer` (`GetTZGeoJSON`/`GetGeoJSON`) is asserted, not part of `F`:
  `f.(tzf.GeoJSONer)`. Every constructor's result satisfies it. Both
  methods return serialized GeoJSON bytes — the boundary-file types are
  internal (`internal/convert`), not public API (decision 2026-08-28).
- Internally: unexported `finder` (storage-generic `finderCore` →
  `finderImpl[int32]`), `fuzzyIndex` (FUZZY hash maps), `defaultFinder`
  (fuzzy + polygon composition), `inplace.Finder`. The reference
  implementation for parity lives in `internal/pbref`.

## v1 Architecture (historical — the v1 line lives on its own branch)

### Finder Types (`tzf.go`, `tzf_fuzzy.go`, `tzf_default_finder.go`)

Three finder implementations share the interface in `f.go`:

| Finder | Mechanism | Memory | Speed |
|--------|-----------|--------|-------|
| `Finder` | Polygon point-in-polygon + grid index | ~30MB lite / ~150MB full | moderate |
| `FuzzyFinder` | Pre-indexed map tiles | ~2.4MB | fastest |
| `DefaultFinder` | FuzzyFinder first, Finder fallback (±0.02°) | ~32MB | fast |

## v2 Runtime Internals

### Embedded Binary Format `.tzb` / `.tzm` (`internal/embedbin`, `tzf_tzb.go`, `tzf_tzm.go`)

Sectioned little-endian container (format 1.1): header with a profile byte,
CRC32 footer, optional dense `GRID` and `FUZZY` (type 10,
preindex tiles as one sorted TileID array) sections. Two profiles share the
container: **E** (`.tzb`, profile 0) is the chunked varint layout above;
**M** (`.tzm`, profile 1) replaces the chunk machinery with `FLATRINGDIR`
(type 13, 24-byte records) over one contiguous `FLATPOINTS` (type 12,
8-byte-aligned `(i32,i32)` pairs, junction dedup pre-expanded) so the file
*is* the query-time structure; `YSTRIPES` (type 14) is assigned but not
emitted. Mandatory sections are per-profile and cross-profile section types
are rejected. Built by `cmd/topo2embed` (`-profile e|m`, `-preindex`
embeds FUZZY, `-chunk` defaults to 64 points since v2.1.0); parity harness
`internal/cmd/embedcompare` (`-tzm` adds the M leg; requires `-preindex` on FUZZY-carrying files so the composed
finders can be checked; `embedenc.VerifyM` derives expected flat rings from
the source pb independently of the encoder; `pbref` is the pb-composed query
reference).

Load paths (all protobuf-free at runtime):

- `NewEmbeddedFinder` / `x.NewFinderFromTZBReaderAt` — in-place queries over
  the compressed file, ~30KB heap (chunk block table + FUZZY zoom ranges),
  ~1.2µs/query PIP on 64-point-chunk data. When the file carries FUZZY,
  `GetTimezoneName` probes it first in place (p50 ~0.33µs);
  `GetTimezoneNames` stays polygon-only. Both build
  `internal/inplace.Finder`; they differ only in how the `embedbin.Reader`
  was opened. Neither backend holds a lock on the query path: the byte-backed
  reader decodes straight off the slice with no per-query state, and the
  ReaderAt backend decodes through a `sync.Pool` of reader views, each
  bound to a private fixed-size workspace (stack buffers would escape
  through the interface). Throughput scales with cores on both
  (`Benchmark*_Parallel_*` in `tzf_test.go`, compare `-cpu 1` vs `-cpu N`).
- `NewFinderFromTZB` — one-pass expansion into `finderImpl[int32]` plus the
  FUZZY hash maps when present (fuzzy-first composition), junction-duplicate
  vertices dropped. Item assembly is parallelized (shared `assembleI32Items`
  with the .tzm loader): ~5× faster load than the old pb path (lite 18.6 ms
  vs 96 ms; full 78.5 ms vs 288 ms).
- `embedbin.(*Reader).TranscodeM` — pb-free `.tzb` → `.tzm` conversion
  (expand rings, copy profile-shared sections byte-wise); output is
  byte-identical to `embedenc.EncodeM` over the same source. Ship the compact
  `.tzb`, build the memory image locally — never distribute `.tzm`
  (`cmd/tzb2tzm`).
- `NewFinderFromTZM` — M-profile memory image: ring slices alias FLATPOINTS
  in place (little-endian hosts; explicit-LE copy fallback elsewhere), GRID
  queried in place via `finderImpl.dense`, YStripes rebuilt at open in
  parallel (~5ms lite), FUZZY composed when present. Query ~312ns; heap
  beyond the retained mapping ~10MB (stripes + items). The source bytes must
  stay live and unmodified.

### GeoJSON Export (`f.go`, `internal/inplace`, `internal/convert`)

`GeoJSONer` (`GetTZGeoJSON(name)` / `GetGeoJSON()`) is a separate exported
interface, deliberately not part of `F` — constructors return `F`, so callers
assert the behavior: `finder.(tzf.GeoJSONer).GetGeoJSON()`. Every finder here
satisfies it (compile-time assertions live next to each type). The expanded
and `.tzm` finders export polygons they already hold; the in-place finder
decodes on demand through `embedbin.(*Reader).ExpandTimezone`, which pulls
only the shared-edge groups the requested timezone's rings reference. Output
is byte-identical between the two paths (`TestInPlaceGeoJSONMatchesExpanded`
checks the whole world). `GetGeoJSON` has no error return, so the in-place
implementation omits an undecodable timezone the way `GetTimezoneName`
treats a lazy read error as no match.

### `x` Package

`github.com/ringsaturn/tzf/v2/x` holds experimental surface, exempt from the
module's semver promise: **a minor-version bump may break it**
(golang.org/x-style, stated in the package doc). Today it holds exactly
`NewFinderFromTZBReaderAt`. It imports the v2 root package plus
`internal/embedbin` and `internal/inplace`; the v2 root package must never
import `x`. It is also the route for in-place queries over caller-owned
bytes (`bytes.NewReader`) — v2 has no `InPlace()` option (W4).

Boundary semantics everywhere match post-#216 `ContainsPointAllowOnEdge`:
a point on a shared border belongs to every touching polygon (exterior rings
allow on-edge, hole rings do not).

## Pipeline Internals

**Protobuf-free** (maintainer decision 2026-08-28): the pipeline's data
structures live in `internal/model` — native Go mirrors of the retired
`tzf.v1` proto schema, field-for-field, imported under the alias `pb` so the
pipeline code reads unchanged. Intermediates serialize with `encoding/gob`
behind a `TZFGOB1\n` magic header (`model.Marshal`/`Unmarshal`/`Clone`; the
ring-segment union members register under stable `tzf.*` names). The proto
schema survives only on the v1 branch; the data build runs directly from
the upstream raw GeoJSON — no translation step exists. Rebuilding from
GeoJSON was verified equivalent to the pb-era artifacts (full.tzb
byte-identical; lite differs only via preindex regeneration).

Pipeline packages: `internal/convert` (GeoJSON↔model), `internal/reduce`,
`internal/preindex`, `internal/topology`, `internal/gridindex`,
`internal/polyline`, `internal/polyf`, `internal/preindexexclude`,
`internal/borderchange`, `internal/coverage`, `internal/robust`,
`internal/embedenc` (the embedbin encoder +
`Verify`/`VerifyM`), `internal/pbref` (reference finders reproducing the
deleted v1 query semantics for parity), `internal/parity` (source-parity
tests, gated on `TZF_PARITY_TOPO` / `TZF_PARITY_PREINDEX` pointing at
`.gob` intermediates), and the pipeline CLIs under `cmd/`. The GeoJSON
types live in `internal/convert` alongside the GeoJSON ↔ model conversions.

### Data Pipeline

```
Raw GeoJSON (timezone-boundary-builder)
  └─ cmd/geojson2tzpb
       └─ combined-with-oceans.gob                (Timezones, full precision)
            │
            ├─ cmd/reducetzpb -topology=true
            │    └─ combined-with-oceans.topology.gob   (Timezones, topology-aware D-P simplified)
            │         ├─ cmd/deduplicatetzpb
            │         │    └─ combined-with-oceans.topology.topo.gob   (TopoTimezones)
            │         │         └─ cmd/compresstopotzpb
            │         │              └─ combined-with-oceans.topology.compress.topo.gob  ← lite source
            │         └─ cmd/preindextzpb
            │              └─ combined-with-oceans.topology.preindex.gob ← preindex source
            │
            └─ cmd/deduplicatetzpb
                 └─ combined-with-oceans.topo.gob        (TopoTimezones)
                      └─ cmd/compresstopotzpb
                           └─ combined-with-oceans.compress.topo.gob   ← full source
```

The gob intermediates then feed `topo2embed` (+`tzb2tzm`) to produce the v2
artifact set `github.com/ringsaturn/tzf-dist` will ship (W7): `lite.tzb`
(+FUZZY, backs `NewEmbeddedFinder`), `lite.tzm` (+FUZZY, backs
`NewDefaultFinder`), `full.tzb` (+FUZZY, backs `NewFullFinder`) — all
carrying one `data_version`. Once that set ships, tzf-dist stops publishing
the pb artifacts and the v1 data line is frozen (decision 2026-08-28).

### `internal/topology` Package

The topology-aware simplification engine. Key files:

- **`topology.go`** — `DoWithStats(input, epsilon)` is the main entry point. Pipeline: normalize coordinates → fix winding order → remove zero-length edges → snap T-junction vertices → collect rings + edge index → mark shared edges → mark fixed vertices → pin touching vertices → simplify each ring using topologically consistent Douglas-Peucker with a shared-segment cache → validate fallbacks. `simplifyTimezones(input, epsilon, consistent)` is the implementation; `consistent=false` is plain Douglas-Peucker and exists for tests.
- **`consistent.go`** — the Saalfeld-style consistency test: `simplifyOpenPath` (Douglas-Peucker, same arithmetic and tie-breaking as the orb library's), `vertexGrid` (all source vertices in latitude rows), `chordBlocked` / `enclosed` (exact predicates from `internal/robust`), `pinTouchingVertices`. Reference: Alan Saalfeld (1999), "Topologically Consistent Line Simplification with the Douglas-Peucker Algorithm", Cartography and Geographic Information Science 26(1), 7–18, https://doi.org/10.1559/152304099782424901. The differences from the paper are documented in one place, `internal/topology/README.md` ("Differences from Saalfeld (1999)"); other documents link to it.
- **`dedup.go`** — `BuildTopoTimezones` / `DecodeTopoTimezones`: converts flat `Timezones` into the `TopoTimezones` shared-edge format. Uses `markFixedVerticesForDedup` (the same predicate as the simplifier's) to split rings at the ends of shared chains; a chain is stored once and referenced by every ring that follows it.
- **`validate.go`** — `Validate` / `MustValidateForReduction`: geometry checks (winding, closure, self-intersection, zero-length edges). `ReductionValidateOptions` disables same-direction shared edge checks for disputed-territory data.

**Critical invariants:**
- `normalizeWindings` must be called *before* `snapVertices` and topology analysis so adjacent rings traverse shared boundaries in opposite directions.
- `removeZeroLengthEdges` must run before `collectRings`; source data can contain rings where adjacent (or wrap-around) points are identical, which breaks shared-edge detection.
- `markSharedEdges` marks an edge shared when two or more different rings use it, in any direction, and records the set of rings (`edgeMeta.Group`, a `*ringGroup` compared by pointer). A border can have three or four users where polygons overlap on purpose: the Xinjiang border belongs to Asia/Urumqi, Asia/Shanghai and the neighbouring zone (61,224 such edges on 2026f). An edge one ring uses twice stays unshared.
- `markFixedVertices` and `markFixedVerticesForDedup` share one predicate (`markFixedVerticesInRing`): a vertex is fixed at a shared↔non-shared transition, where the group changes, or where it is a node (`vertexDegrees`: edges lead to three or more other vertices). The number of rings at a vertex is not a criterion; fixing every vertex with three rings left 183,570 vertices of 2026f unsimplified (16% of the lite points, Asia/Urumqi's ring 92% fixed) and stored each of those edges once per ring.
- Enclave rings (hole whose shape = another timezone's exterior) are detected by `isEntirelyShared`; all rings of the group rotate to the lexicographically smallest vertex (`findCanonicalStart`) before entering the shared-segment cache and before `segmentizeRing` keys the chain, so the simplification results are identical and the chain is stored once (in full data the source starts the two rings at different vertices).
- Simplified rings failing `hasSelfIntersection` (≤100 pts, O(n²)) or `ringHasZeroLengthEdge` fall back to the original unmodified input ring via `getOriginalRing`.
- `snapVertices` judges "vertex on a neighbour's edge" at the precision the coordinates are stored at (`snapToleranceFor`: 1e-6 plus 1.5 float32 spacings, 2.4e-5° beyond 128°). The model stores float32, which moves a junction vertex off the edge by more than the fixed 1e-6 at high longitudes; an unsnapped junction leaves a sliver that is uncovered or covered twice.
- `removeZeroLengthEdges` merges near-duplicate vertices (adjacent, under 1e-6° apart) through one global map (`nearDuplicateVertices`), so every ring keeps the same survivor. Dropping by ring order made the two rings along a border keep different vertices and unshared the border.
- A chord within epsilon is accepted only when the closed region between the source stretch and the chord contains no source vertex other than the stretch's own (`chordBlocked`); a rejected chord is split at its furthest vertex. The test runs against source vertices, never against simplified neighbours, so the result is independent of ring order and both rings of a shared chain still get one cached result. Simplified borders therefore cross only where source borders cross, and simplification cannot turn a covered area into an uncovered one (TBB 2026f, epsilon 0.001: 550 chords rejected, 0 crossing edge pairs, 0 gaps; plain Douglas-Peucker leaves 129 pairs and 17 gaps). Regression tests: `coverage_test.go`, `consistent_test.go`, `TestDo_ExteriorKeepsBumpAroundHole`; each fails with `consistent=false`.
- `pinTouchingVertices` runs after `markFixedVertices`, simplification path only. It fixes vertices that are no node and still share their coordinates with a ring vertex outside their shared chain: a ring running along one of its own edges twice (0 on 2026f). Two rings meeting in a point with no shared edge make a node, fixed by `markFixedVertices` (8 on 2026f). `chordBlocked` treats a stretch's own coordinates as part of the path, which is only correct when no other ring passes through them.
- `escapedHoleRings` and the self-intersection fallback remain as checks on the result. With the consistency test an exterior cannot pass over its holes' vertices, so the hole-escape tests run `simplifyTimezones(..., false)` to reach that code.

### `internal/reduce` Package

- `reduce.go`: `DoTopologyAwareWithStats` wraps `topology.DoWithStats` + `MustValidateForReduction`.
- `compress.go`: polyline encode/decode for `Timezones` → `CompressedTimezones`.
- `compress_topo.go`: `CompressTopoTimezones` / `DecompressTopoTimezones` for `TopoTimezones` ↔ `CompressedTopoTimezones`; edge ID references pass through unchanged. `DecompressedPolylineBytesToPoints` decodes shared-edge bytes directly into `pb.Point` slices.

### `internal/geom` Package

Zero-external-dependency polygon geometry engine, replacing `tidwall/geojson`.

Core types are generic over the coordinate storage type `Coord`
(`~int32 | ~float64`): `PointOf[T]` / `RingOf[T]` / `PolygonOf[T]`, with
aliases `Point`/`Ring`/`Polygon` (float64, degree space) and
`I32Point`/`I32Ring`/`I32Polygon` (1e5-scaled int32, `I32Scale`). The type
parameter only governs storage; all arithmetic runs in float64 — queries scale
the point once (`scale` field: 1 or 1e5) and convert segment endpoints in
registers, so results are identical across storage types. int32/float64 have
different GC shapes, so both instantiations are fully monomorphised.

| File | Content |
|------|---------|
| `type.go` | `Coord` constraint; `PointOf[T]`, `Rect`; `I32Scale` |
| `ring.go` | `RingOf[T]`: open-ring representation, `ringBounds`, `ringAreaAndPerimeter` (Shoelace + perimeter, storage space) |
| `ystripes.go` | `yStripesIndex`: horizontal stripe PIP index in storage space; stripe count = max(32, ⌊n × circularity⌋); per-segment Y ranges recomputed from ring endpoints at query time (not stored); uint32 indices |
| `pip.go` | `raycastSeg` ray-casting (with `math.Nextafter` vertex deduplication); `ringContainsPoint[T]` |
| `polygon.go` | `PolygonOf[T]` (exterior + holes); `Poly` interface; `NewPolygon`/`NewI32Polygon`; `ContainsPoint`; `ContainsPoly` |

`Finder` builds `geom.PolygonOf` objects at load time; queries are allocation-free.

### `internal/polyf` Package

Generic point-in-polygon finder, replacing `github.com/ringsaturn/polyf` + `mitchellh/mapstructure`.

- `polyf.go`: `F[T]` (linear scan) and `RF[T]` (R-Tree–accelerated via `tidwall/rtree`) finders; `Item[T]` holds `*geom.Polygon` + value.
- `featurecollection.go`: `BoundaryFile[T]` GeoJSON FeatureCollection parser using `json.RawMessage`; no reflection.

Used by `preindex/exclude.go` and `convert/convert.go`.

### `internal/polyline` Package

Google Maps Encoded Polyline codec, replacing `github.com/twpayne/go-polyline`.

- `polyline.go`: `EncodeCoords` / `DecodeCoords` (delta + zig-zag, scale=1e5, 2D).

Used by `reduce/compress.go` and `reduce/compress_topo.go`.

### `internal/coverage` and `internal/robust` Packages

`coverage.Analyze(polygons, domain)` returns every region of the domain that
no polygon covers (`Report.Gaps()`: the domain minus the union of the
polygons) and every region several cover (`Report.Overlaps()`: the
intersection of the polygons it names). Each `Region` is a polygon
(`Exterior` counter-clockwise, `Holes` clockwise, both closed) with its area
(m² on the sphere and square degrees), bounding box, a point inside and the
zones found at that point. The result is exact for the coordinates given: no
sampling, no tolerance.

- Method (`arrangement.go`): each ring edge is read with its polygon on the
  left; an edge two rings traverse in opposite directions cancels. The
  remaining edges (1.3% of full 2026f, 1.4% of lite) bound exactly the regions
  whose cover count is not 1. `subdivide` cuts them where they cross or
  touch, `newGraph` builds the half-edge graph of the pieces and traces the
  face boundaries, `graph.sweep` counts the faces slab by slab and sums
  their areas, `graph.ring` returns a boundary's corners.
- A crossing point keeps its rational coordinates (`vertex.x`/`y`,
  `math/big.Rat`) until the rings are written. Rounding it earlier and
  cutting again does not terminate: three borders within a float64 step of
  each other are bent across one another by every rounded point. Orderings
  use a float64 filter widened by the slope of the pieces
  (`sweepEdge.slack`), with a `big.Rat` fallback.
- A face has one cover count but can have several zone sets, where one
  polygon lies over the border between two others. `graph.splitOverlaps`
  puts the cancelled borders near overlap faces back as zero-weight pieces
  and divides the faces by the zones found in them. The raw 2026f source has
  121 overlap faces and 199 overlaps by zone set; the built files have 47
  either way.
- The domain is handled as one more polygon ("outside") whose hole is the
  domain, so an uncovered strip along the domain border is reported too.
- The count is a winding sum. It equals what ray casting finds when rings
  are simple and holes nested; a self-crossing ring can differ. `Zones`
  comes from the finder's own `geom` point-in-polygon at `Region.At`, and
  the tests require `Layers == len(Zones)` on random inputs.
- `FromTimezones` takes model data; `FromExpanded` + `AnalyzeScaled` analyse
  a `.tzb` on its integer 1e-5 grid, the coordinates queries run on.
- `robust.Orient` is the exact orientation predicate (Shewchuk error bound,
  `big.Rat` fallback, also when a product underflows or overflows).
- Tests: `geometry_test.go` checks rings on hand-built cases and against
  point queries on random polygons, including borders one float32 step and
  one float64 step apart.
- Cost on 2026f (Apple M3 Max, one run each): full `.topo.gob` 2.2 s
  / 627 MB peak RSS, `full.tzb` 1.8 s / 511 MB, `lite.tzb` 0.18 s / 58 MB.

### CLI Tools (`cmd/`)

| Tool | Input | Output | Purpose |
|------|-------|--------|---------|
| `geojson2tzpb` | GeoJSON | `.gob` (Timezones) | GeoJSON → pipeline model |
| `reducetzpb` | `.gob` (Timezones) | `.topology.gob` | Topology-aware D-P simplification |
| `deduplicatetzpb` | `.gob` (Timezones) | `.topo.gob` (TopoTimezones) | Shared-edge deduplication |
| `compresstopotzpb` | `.topo.gob` | `.compress.topo.gob` (CompressedTopoTimezones) | Polyline compress topo format |
| `compresstzpb` | `.gob` | `.compress.gob` (CompressedTimezones) | Polyline compress flat format |
| `preindextzpb` | `.topology.gob` | `.preindex.gob` | Tile pre-indexing |
| `topo2embed` | `.compress.topo.gob` (+`-preindex .preindex.gob`) | `.tzb` / `.tzm` | Embedded binary encoder (`-profile e\|m`) |
| `tzb2tzm` | `.tzb` | `.tzm` | pb-free transcode to the memory profile |
| `checkcoverage` | any pipeline `.gob` or `.tzb` | report, exit status, optional GeoJSON | Coverage gate: lists uncovered and multiply covered regions; exit 1 when uncovered area exceeds `-max-gap-area` (default 0); `-geojson file` writes every region as a polygon |
| `tzf` | — | — | CLI lookup over `NewDefaultFinder` |

The `*tzpb` command names are a v1-era holdover (there is no protobuf in the
pipeline any more); they are kept because the data-build workflow and
tzf-dist's `build.yml` invoke them by name.

## Known Data Quirks

- **Antimeridian (-180°/+180°):** `normalizeLng` (-180→+180) is used only for topology key matching (`newPointKey`/`newEdgeKey`), never to mutate geometric coordinates. Mixing signs in the same ring corrupts `signedArea` and winding detection.
- **Disputed territories:** Some timezone pairs share edges in the same direction (e.g. Israel/Palestine). `ReductionValidateOptions` disables `CheckSameDirectionSharedEdges` to allow this.
- **Source data zero-length edges:** Certain rings (e.g. Macau border-crossing building outline) have duplicate adjacent vertices in the upstream data; these must be stripped before topology analysis.
- **Fallback rings:** ~200 rings simplify to degenerate or self-intersecting shapes and revert to original geometry. They are mostly tiny island outlines and building-footprint enclaves.
- **Intentional overlaps:** upstream lists 26 zone pairs in `expectedZoneOverlaps.json` whose polygons overlap on purpose. The Germany–Luxembourg border rivers are a condominium: each polygon extends to the far bank, so the two borders are separate lines a river width apart and only 133 of Luxembourg's 18,079 edges coincide with a Berlin edge. Such borders are single-use edges, simplified per ring. Plain Douglas-Peucker moved the two lines past each other where the strip is narrower than 2·epsilon and left areas no polygon covered (21,899 m² near 6.13°E 50.03°N on 2026f); the consistency test in `consistent.go` prevents that. `checkcoverage` reports these overlaps (47 regions in `lite.tzb`), it does not fail on them.
- **Published data and the coverage gate:** `tzf-dist v0.0.2026-f` was built with tzf v2.1.3, before the snapping and consistency fixes, and fails `checkcoverage` (lite.tzb 63 gaps / 308,604 m², the largest 149,547 m² at 7.5°W 69.35°S; full.tzb 49 gaps / 276,281 m²). `tzf-dist v0.0.2026-f-fix1` is the same upstream release built with tzf `82c3b2c` and has 0 gaps in both files; this module requires it from v2.3.1. Both builds report `data_version` `2026f`: the suffix exists in the module version only. `scripts/build-tzf-dist-dev.sh` and tzf-dist's `build.yml` run the gate after generating the files, and either build fails when a gap remains.
