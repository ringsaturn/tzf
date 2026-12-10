// CLI tool that checks how the polygons of a pipeline file cover the world:
// it lists the areas no timezone covers and the areas several cover, and
// exits with status 1 when the uncovered area exceeds the allowed total.
//
// It reads every stage of the pipeline, so a gap can be traced to the stage
// that introduced it:
//
//	checkcoverage combined-with-oceans.gob                        (Timezones)
//	checkcoverage combined-with-oceans.topology.topo.gob          (TopoTimezones)
//	checkcoverage combined-with-oceans.topology.compress.topo.gob (CompressedTopoTimezones)
//	checkcoverage lite.tzb                                        (the shipped file, on its integer grid)
//
// With -geojson it also writes every region as a polygon, to look at on a
// map next to the data:
//
//	checkcoverage -geojson regions.geojson lite.tzb
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ringsaturn/tzf/v2/internal/coverage"
	"github.com/ringsaturn/tzf/v2/internal/embedbin"
	"github.com/ringsaturn/tzf/v2/internal/geom"
	pb "github.com/ringsaturn/tzf/v2/internal/model"
	"github.com/ringsaturn/tzf/v2/internal/reduce"
	"github.com/ringsaturn/tzf/v2/internal/topology"
)

func main() {
	format := flag.String("format", "auto", "input format: auto (by file name), timezones, topo, compress-topo or tzb")
	top := flag.Int("top", 20, "number of gaps and of overlapping zone sets to list, largest first; 0 lists all")
	maxGapArea := flag.Float64("max-gap-area", 0, "total uncovered area in m² above which the exit status is 1; negative never fails")
	geojson := flag.String("geojson", "", "file to write every gap and overlap to, as a GeoJSON FeatureCollection of polygons")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "usage: %s [flags] <file.gob|file.tzb>\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}

	report, err := analyze(flag.Arg(0), *format)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *geojson != "" {
		if err := writeGeoJSON(*geojson, report); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	gaps, overlaps := report.Gaps(), report.Overlaps()
	fmt.Println(report)

	fmt.Printf("gaps: %d regions, %s\n", len(gaps), area(coverage.TotalArea(gaps)))
	for _, gap := range limit(gaps, *top) {
		fmt.Printf("  %s at %.7f,%.7f\n", area(gap.Area), gap.At[0], gap.At[1])
	}
	if n := len(gaps) - len(limit(gaps, *top)); n > 0 {
		fmt.Printf("  … %d more\n", n)
	}

	sets := zoneSets(overlaps)
	fmt.Printf("overlaps: %d regions in %d zone sets, %s\n", len(overlaps), len(sets), area(coverage.TotalArea(overlaps)))
	for _, set := range limit(sets, *top) {
		fmt.Printf("  %s in %d regions, largest at %.7f,%.7f: %s\n", area(set.area), set.regions, set.at[0], set.at[1], set.zones)
	}
	if n := len(sets) - len(limit(sets, *top)); n > 0 {
		fmt.Printf("  … %d more\n", n)
	}

	if total := coverage.TotalArea(gaps); *maxGapArea >= 0 && total > *maxGapArea {
		fmt.Fprintf(os.Stderr, "uncovered area %s exceeds the allowed %s\n", area(total), area(*maxGapArea))
		os.Exit(1)
	}
}

func analyze(path, format string) (*coverage.Report, error) {
	if format == "auto" {
		switch {
		case strings.HasSuffix(path, ".tzb"):
			format = "tzb"
		case strings.HasSuffix(path, ".compress.topo.gob"):
			format = "compress-topo"
		case strings.HasSuffix(path, ".topo.gob"):
			format = "topo"
		default:
			format = "timezones"
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch format {
	case "timezones":
		input := &pb.Timezones{}
		if err := pb.Unmarshal(raw, input); err != nil {
			return nil, err
		}
		return coverage.Analyze(coverage.FromTimezones(input), coverage.World), nil
	case "topo":
		input := &pb.TopoTimezones{}
		if err := pb.Unmarshal(raw, input); err != nil {
			return nil, err
		}
		return coverage.Analyze(coverage.FromTimezones(topology.DecodeTopoTimezones(input)), coverage.World), nil
	case "compress-topo":
		input := &pb.CompressedTopoTimezones{}
		if err := pb.Unmarshal(raw, input); err != nil {
			return nil, err
		}
		decoded := topology.DecodeTopoTimezones(reduce.DecompressTopoTimezones(input))
		return coverage.Analyze(coverage.FromTimezones(decoded), coverage.World), nil
	case "tzb":
		reader, err := embedbin.Open(raw)
		if err != nil {
			return nil, err
		}
		expanded, err := reader.Expand()
		if err != nil {
			return nil, err
		}
		return coverage.AnalyzeScaled(coverage.FromExpanded(expanded), coverage.World.Scale(geom.I32Scale), geom.I32Scale), nil
	}
	return nil, fmt.Errorf("unknown format %q", format)
}

// The GeoJSON written by -geojson: one Polygon feature per region. Rings
// follow RFC 7946, exterior counter-clockwise and holes clockwise, which is
// how the report has them.
type featureCollection struct {
	Type     string    `json:"type"`
	Features []feature `json:"features"`
}

type feature struct {
	Type       string     `json:"type"`
	Properties properties `json:"properties"`
	Geometry   geometry   `json:"geometry"`
}

type properties struct {
	// Kind is "gap" or "overlap".
	Kind string `json:"kind"`
	// Layers is the number of polygons covering the region.
	Layers int `json:"layers"`
	// Zones are the polygons found at At.
	Zones []string `json:"zones"`
	// AreaM2 is the area on the sphere in square metres.
	AreaM2 float64 `json:"area_m2"`
	// At is a point inside the region.
	At [2]float64 `json:"at"`
}

type geometry struct {
	Type        string         `json:"type"`
	Coordinates [][][2]float64 `json:"coordinates"`
}

func toGeoJSON(report *coverage.Report) featureCollection {
	collection := featureCollection{Type: "FeatureCollection", Features: make([]feature, 0, len(report.Regions))}
	for _, region := range report.Regions {
		kind := "overlap"
		if region.Layers == 0 {
			kind = "gap"
		}
		collection.Features = append(collection.Features, feature{
			Type: "Feature",
			Properties: properties{
				Kind:   kind,
				Layers: region.Layers,
				Zones:  append([]string{}, region.Zones...),
				AreaM2: region.Area,
				At:     region.At,
			},
			Geometry: geometry{
				Type:        "Polygon",
				Coordinates: append([][][2]float64{region.Exterior}, region.Holes...),
			},
		})
	}
	return collection
}

func writeGeoJSON(path string, report *coverage.Report) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(file).Encode(toGeoJSON(report)); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// zoneSet sums the overlaps found between one set of zones.
type zoneSet struct {
	zones   string
	regions int
	area    float64
	// at is the reported point of the set's largest region.
	at [2]float64
}

// zoneSets groups overlaps by the zones found in them, largest total first.
// Regions arrive largest first, so the first of a set is its largest.
func zoneSets(overlaps []coverage.Region) []zoneSet {
	index := make(map[string]int)
	var sets []zoneSet
	for _, region := range overlaps {
		zones := slices.Clone(region.Zones)
		slices.Sort(zones)
		key := strings.Join(slices.Compact(zones), " + ")
		i, ok := index[key]
		if !ok {
			i = len(sets)
			index[key] = i
			sets = append(sets, zoneSet{zones: key, at: region.At})
		}
		sets[i].regions++
		sets[i].area += region.Area
	}
	slices.SortStableFunc(sets, func(a, b zoneSet) int {
		switch {
		case a.area > b.area:
			return -1
		case a.area < b.area:
			return 1
		}
		return strings.Compare(a.zones, b.zones)
	})
	return sets
}

func limit[T any](items []T, n int) []T {
	if n > 0 && len(items) > n {
		return items[:n]
	}
	return items
}

// area formats square metres with a unit that keeps the number short.
func area(m2 float64) string {
	switch {
	case m2 >= 1e6:
		return fmt.Sprintf("%.6g km²", m2/1e6)
	case m2 >= 1 || m2 == 0:
		return fmt.Sprintf("%.6g m²", m2)
	case m2 >= 1e-4:
		return fmt.Sprintf("%.6g cm²", m2*1e4)
	}
	return fmt.Sprintf("%.6g mm²", m2*1e6)
}
