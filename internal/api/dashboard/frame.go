// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/oss-rebuild/pkg/act"
	"github.com/google/oss-rebuild/pkg/act/api"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
)

// Section is one page in the sidebar with the figure that sums it up and a
// sparkline of how the figure got there.
type Section struct {
	Label, Href  string
	Figure, Unit string // empty when the figure could not be read
	Spark        string // SVG path data in the 56 by 18 sparkline box
	Bars         bool   // Spark outlines filled bars rather than a line
}

// Frame is what the layout shows around every page's content.
type Frame struct {
	Sections []Section // nil renders the sections without figures
	AsOf     string    // the snapshot's freshness
}

const (
	homeSection = iota
	coverageSection
	packagesSection
	resourcesSection
)

var sections = []Section{
	homeSection:      {Label: "Home", Href: "/"},
	coverageSection:  {Label: "Coverage", Href: "/coverage"},
	packagesSection:  {Label: "Packages", Href: "/packages"},
	resourcesSection: {Label: "Resources", Href: "/resources"},
}

// Nav lists the sidebar's sections.
func (f Frame) Nav() []Section {
	if f.Sections == nil {
		return sections
	}
	return f.Sections
}

func (f *Frame) setFrame(v Frame) { *f = v }

// Framed fills the frame of the page h returns, for page data that embeds
// Frame. The snapshot's figures come from pages like a top-level page's data.
func Framed[I act.Input, O any](pages *SnapshotPages, h api.HandlerFn[I, O, *Deps]) api.HandlerFn[I, O, *Deps] {
	snapshot := pages.snapshotFrame()
	return func(ctx context.Context, req I, deps *Deps) (*O, error) {
		o, err := h(ctx, req, deps)
		if f, ok := any(o).(interface{ setFrame(Frame) }); ok && o != nil && err == nil {
			f.setFrame(loadFrame(ctx, snapshot, deps))
		}
		return o, err
	}
}

// frameRequest keys the snapshot's figures, of which there is one set.
type frameRequest struct{}

func (frameRequest) Validate() error { return nil }

// snapshotFrame serves the snapshot's figures, which change only with it.
func (s *SnapshotPages) snapshotFrame() api.HandlerFn[frameRequest, Frame, *Deps] {
	s.frameOnce.Do(func() {
		s.frame = PerSnapshot(s, func(_ context.Context, _ frameRequest, deps *Deps) (*Frame, error) {
			f, err := loadSnapshotFrame(deps.Analytics)
			return &f, err
		}, nil)
	})
	return s.frame
}

// loadFrame reads the sidebar's figures. A figure that fails to load is left
// out rather than failing the page.
func loadFrame(ctx context.Context, snapshot api.HandlerFn[frameRequest, Frame, *Deps], deps *Deps) Frame {
	f := Frame{Sections: append([]Section(nil), sections...)}
	if deps.Analytics != nil {
		if sf, err := snapshot(ctx, frameRequest{}, deps); err == nil {
			f.AsOf = sf.AsOf
			copy(f.Sections, sf.Sections)
		}
	}
	return f
}

func loadSnapshotFrame(a Analytics) (Frame, error) {
	f := Frame{Sections: append([]Section(nil), sections...)}
	f.AsOf = asOf(a)
	r, err := loadReproduced(a)
	if err != nil {
		return f, err
	}
	endDay := a.Freshness().UTC().Truncate(24 * time.Hour)
	total := r.Total()
	f.Sections[homeSection].Figure, f.Sections[homeSection].Unit, f.Sections[homeSection].Spark = groupDigits(total.Versions), "versions", sparkLine(windowSteps(r.Versions, endDay, analyticsWindowDays))
	f.Sections[packagesSection].Figure, f.Sections[packagesSection].Unit, f.Sections[packagesSection].Spark = groupDigits(total.Packages), "packages", sparkLine(windowSteps(r.Packages, endDay, analyticsWindowDays))
	if top := r.Top(); top.Packages > 0 {
		var shares []float64
		for _, e := range r.Ecos {
			if t := e.Top(); t.Packages > 0 {
				shares = append(shares, t.Share())
			}
		}
		f.Sections[coverageSection].Figure = fmt.Sprintf("%.1f%%", top.Share())
		f.Sections[coverageSection].Unit, f.Sections[coverageSection].Spark, f.Sections[coverageSection].Bars = "top 1k", sparkBars(shares, 100), true
	}
	today := endDay.Format(time.DateOnly)
	var builds int64
	byDay := map[string]int64{}
	var firstDay string
	err = forEachRow(a, `
		SELECT day, sum(attempts) FROM ecosystem_daily
		WHERE day >= '`+endDay.AddDate(0, 0, -(analyticsWindowDays-1)).Format(time.DateOnly)+`' GROUP BY 1 ORDER BY 1`,
		func(stmt *sqlite3.Stmt) error {
			day, n := stmt.ColumnText(0), stmt.ColumnInt64(1)
			if firstDay == "" {
				firstDay = day
			}
			byDay[day] = n
			if day == today {
				builds = n
			}
			return nil
		})
	if err != nil {
		return f, errors.Wrap(err, "querying daily builds")
	}
	var days []int64
	if start, err := time.Parse(time.DateOnly, firstDay); err == nil {
		for d := start; !d.After(endDay); d = d.AddDate(0, 0, 1) {
			days = append(days, byDay[d.Format(time.DateOnly)])
		}
	}
	f.Sections[resourcesSection].Figure, f.Sections[resourcesSection].Unit, f.Sections[resourcesSection].Spark = groupDigits(builds), "builds today", sparkLine(days)
	return f, nil
}

// windowSteps samples a cumulative [unixDay, count] series once per UTC day
// over the last days calendar days through endDay, clamping the start to the
// first recorded day so short histories do not open with empty padding.
func windowSteps(steps [][2]int64, endDay time.Time, days int) []int64 {
	if len(steps) == 0 {
		return nil
	}
	const daySec = 24 * 60 * 60
	end := endDay.Unix()
	start := max(steps[0][0], end-int64(days-1)*daySec)
	if start > end {
		return nil
	}
	ys := make([]int64, 0, int((end-start)/daySec)+1)
	var cur int64
	i := 0
	for t := start; t <= end; t += daySec {
		for i < len(steps) && steps[i][0] <= t {
			cur = steps[i][1]
			i++
		}
		ys = append(ys, cur)
	}
	return ys
}

// sparkLine draws ys left to right across the sparkline box, scaled to their
// maximum.
func sparkLine(ys []int64) string {
	if len(ys) < 2 {
		return ""
	}
	peak := int64(1)
	for _, y := range ys {
		peak = max(peak, y)
	}
	var b strings.Builder
	for i, y := range ys {
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&b, "%s%.1f %.1f", cmd, float64(i)*56/float64(len(ys)-1), 16-14*float64(y)/float64(peak))
	}
	return b.String()
}

// sparkBars draws ys as bars on the sparkline box's baseline, scaled so peak
// fills its height.
func sparkBars(ys []float64, peak float64) string {
	if len(ys) == 0 {
		return ""
	}
	step := 56 / float64(len(ys))
	var b strings.Builder
	for i, y := range ys {
		x := float64(i) * step
		fmt.Fprintf(&b, "M%.1f 16V%.1fH%.1fV16Z", x+step*0.1, 16-14*min(y/peak, 1), x+step*0.8)
	}
	return b.String()
}
