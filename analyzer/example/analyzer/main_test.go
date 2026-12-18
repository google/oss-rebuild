// Copyright 2026 Google LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"testing"

	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"google.golang.org/api/option"
)

func TestAnalyzerInit(t *testing.T) {
	prev := *findingsBucket
	*findingsBucket = "example-findings"
	t.Cleanup(func() { *findingsBucket = prev })
	ctx := context.WithValue(context.Background(), rebuild.GCSClientOptionsID, []option.ClientOption{option.WithoutAuthentication()})
	deps, err := AnalyzerInit(ctx)
	if err != nil {
		t.Fatalf("AnalyzerInit() error = %v", err)
	}
	asset := rebuild.Asset{Type: "finding", Target: rebuild.Target{Ecosystem: rebuild.NPM, Package: "pkg", Version: "1.0.0", Artifact: "pkg-1.0.0.tgz"}}
	want := "gs://example-findings/npm/pkg/1.0.0/pkg-1.0.0.tgz/finding"
	if got := deps.Findings.URL(asset).String(); got != want {
		t.Errorf("Findings.URL() = %q, want %q", got, want)
	}
}
