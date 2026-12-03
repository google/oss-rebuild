// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package dashboard

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// frameTables hold the snapshot tables the frame's figures read.
var frameTables = []string{
	`CREATE TABLE snapshot_meta (built_at TEXT, watermark TEXT, source_project TEXT, tool_version TEXT)`,
	`INSERT INTO snapshot_meta VALUES ('2026-08-31T23:02:00.000Z', '2026-08-31T23:00:00.000Z', '', '')`,
	`CREATE TABLE version_stats (ecosystem TEXT, package TEXT, version TEXT, first_succeeded_at TEXT)`,
	`INSERT INTO version_stats VALUES
			('npm', 'a', '1', '2026-08-29T10:00:00Z'), ('npm', 'a', '2', '2026-08-30T10:00:00Z'),
			('npm', 'b', '1', '2026-08-30T11:00:00Z'), ('npm', 'c', '1', NULL),
			('pypi', 'a', '1', '2026-08-31T09:00:00Z')`,
	`CREATE TABLE popularity_tiers (ecosystem TEXT, tier INT, packages INT, reproduced INT, not_reproduced INT, retrying INT, in_flight INT, queued INT)`,
	`INSERT INTO popularity_tiers VALUES ('npm', 100, 100, 90, 10, 0, 0, 0), ('npm', 1000, 1000, 900, 100, 0, 0, 0), ('pypi', 1000, 1000, 700, 300, 0, 0, 0)`,
	`CREATE TABLE ecosystem_daily (day TEXT, ecosystem TEXT, attempts INT)`,
	`INSERT INTO ecosystem_daily VALUES ('2026-08-01', 'npm', 99), ('2026-08-31', 'npm', 5), ('2026-09-01', 'npm', 1200), ('2026-09-01', 'pypi', 34)`,
}

func TestLoadSnapshotFrame(t *testing.T) {
	a := newMemAnalytics(t, frameTables...)
	f, err := loadSnapshotFrame(a)
	if err != nil {
		t.Fatal(err)
	}
	type fig struct{ Figure, Unit string }
	var got []fig
	for _, s := range f.Sections {
		got = append(got, fig{s.Figure, s.Unit})
	}
	want := []fig{{"4", "versions"}, {"80.0%", "top 1k"}, {"3", "packages"}, {"1,234", "builds today"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("figures diff (-want +got):\n%s", diff)
	}
	if !strings.HasPrefix(f.Sections[homeSection].Spark, "M0.0 ") || f.Sections[coverageSection].Bars != true {
		t.Errorf("sparks = %q, %q", f.Sections[homeSection].Spark, f.Sections[coverageSection].Spark)
	}
}

func TestWindowSteps(t *testing.T) {
	day := func(y int, m time.Month, d int) int64 {
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix()
	}
	end := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		steps [][2]int64
		days  int
		want  []int64
	}{
		{
			name: "Empty",
			days: 5,
		},
		{
			name:  "ShorterThanWindow",
			steps: [][2]int64{{day(2026, 9, 8), 2}, {day(2026, 9, 10), 5}},
			days:  30,
			want:  []int64{2, 2, 5},
		},
		{
			name:  "CarryForwardAcrossFloor",
			steps: [][2]int64{{day(2025, 1, 1), 10}, {day(2026, 9, 6), 25}, {day(2026, 9, 9), 40}},
			days:  4,
			want:  []int64{25, 25, 40, 40},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, windowSteps(tc.steps, end, tc.days)); diff != "" {
				t.Errorf("windowSteps mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFramedNilPage(t *testing.T) {
	h := Framed(&SnapshotPages{}, func(context.Context, PackagesRequest, *Deps) (*PackagesData, error) { return nil, nil })
	if o, err := h(context.Background(), PackagesRequest{}, &Deps{}); o != nil || err != nil {
		t.Errorf("Framed = %v, %v, want nil, nil", o, err)
	}
}

func TestFramedServesTheWarmedFrame(t *testing.T) {
	ctx := context.Background()
	a := newMemAnalytics(t, frameTables...)
	deps := &Deps{Analytics: a}
	pages := &SnapshotPages{}
	h := func(context.Context, testPageReq, *Deps) (*PackagesData, error) { return &PackagesData{}, nil }
	Framed(pages, h)
	framed := Framed(pages, h)
	if len(pages.pages) != 1 {
		t.Fatalf("%d snapshot pages, want the one frame every Framed page shares", len(pages.pages))
	}
	pages.pages[0].warm(ctx, deps)
	// The figures are read once per version, so a page after the warm reads
	// none of the tables.
	if err := a.db.Exec(`DROP TABLE snapshot_meta`); err != nil {
		t.Fatal(err)
	}
	d, err := framed(ctx, testPageReq{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if d.Frame.AsOf == "" || d.Frame.Sections[homeSection].Figure != "4" {
		t.Errorf("frame = %+v, want the warmed figures", d.Frame)
	}
}

func TestLayoutRendersSections(t *testing.T) {
	render := func(f Frame) string {
		var buf bytes.Buffer
		if err := PackagesTmpl.Execute(&buf, &PackagesData{Frame: f}); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	bare := render(Frame{})
	for _, want := range []string{`<a href="/coverage"><span class="sec-label">Coverage</span></a>`} {
		if !strings.Contains(bare, want) {
			t.Errorf("frameless page lacks %s", want)
		}
	}
	full := render(Frame{AsOf: "2026-08-31 23:00:00 UTC", Sections: []Section{{Label: "Home", Href: "/", Figure: "4", Unit: "versions", Spark: "M0 1L56 2"}}})
	for _, want := range []string{`<path d="M0 1L56 2"/>`, `<span class="sec-fig">4 <span class="sec-unit">versions</span></span>`, `Snapshot 2026-08-31 23:00:00 UTC`} {
		if !strings.Contains(full, want) {
			t.Errorf("framed page lacks %s", want)
		}
	}
}
