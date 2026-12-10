package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ringsaturn/tzf/v2/internal/coverage"
)

// A frame lying on a box that covers half the domain: one overlap with a
// hole and one gap.
func TestWriteGeoJSON(t *testing.T) {
	frame := coverage.Polygon{
		Name:     "Frame",
		Exterior: [][2]float64{{1, 1}, {4, 1}, {4, 4}, {1, 4}},
		Holes:    [][][2]float64{{{2, 2}, {3, 2}, {3, 3}, {2, 3}}},
	}
	box := coverage.Polygon{Name: "Box", Exterior: [][2]float64{{0, 0}, {5, 0}, {5, 5}, {0, 5}}}
	domain := coverage.Rect{Min: [2]float64{0, 0}, Max: [2]float64{10, 5}}
	report := coverage.Analyze([]coverage.Polygon{box, frame}, domain)

	path := filepath.Join(t.TempDir(), "regions.geojson")
	if err := writeGeoJSON(path, report); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got featureCollection
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Type != "FeatureCollection" || len(got.Features) != 2 {
		t.Fatalf("collection = %+v", got)
	}

	// Regions come largest first: the gap is 25 square degrees, the overlap 8.
	gap, overlap := got.Features[0], got.Features[1]
	if gap.Type != "Feature" || gap.Geometry.Type != "Polygon" {
		t.Fatalf("feature = %+v", gap)
	}
	if gap.Properties.Kind != "gap" || gap.Properties.Layers != 0 || gap.Properties.Zones == nil || len(gap.Properties.Zones) != 0 {
		t.Fatalf("gap properties = %+v", gap.Properties)
	}
	wantGap := [][2]float64{{5, 0}, {10, 0}, {10, 5}, {5, 5}, {5, 0}}
	if len(gap.Geometry.Coordinates) != 1 || !equalRing(gap.Geometry.Coordinates[0], wantGap) {
		t.Fatalf("gap rings = %v", gap.Geometry.Coordinates)
	}

	if overlap.Properties.Kind != "overlap" || overlap.Properties.Layers != 2 || len(overlap.Properties.Zones) != 2 {
		t.Fatalf("overlap properties = %+v", overlap.Properties)
	}
	if overlap.Properties.AreaM2 <= 0 {
		t.Fatalf("overlap area = %v", overlap.Properties.AreaM2)
	}
	wantExterior := [][2]float64{{1, 1}, {4, 1}, {4, 4}, {1, 4}, {1, 1}}
	wantHole := [][2]float64{{2, 2}, {2, 3}, {3, 3}, {3, 2}, {2, 2}}
	rings := overlap.Geometry.Coordinates
	if len(rings) != 2 || !equalRing(rings[0], wantExterior) || !equalRing(rings[1], wantHole) {
		t.Fatalf("overlap rings = %v", rings)
	}
}

func equalRing(a, b [][2]float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
