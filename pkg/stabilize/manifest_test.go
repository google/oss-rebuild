// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package stabilize

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
)

func TestParseManifest(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantMain  map[string]string
		wantEntry []map[string]string
		wantErr   bool
	}{
		{
			name: "basic manifest",
			input: "Manifest-Version: 1.0\r\n" +
				"Created-By: 1.8.0_45-b14 (Oracle Corporation)\r\n" +
				"\r\n",
			wantMain: map[string]string{
				"Manifest-Version": "1.0",
				"Created-By":       "1.8.0_45-b14 (Oracle Corporation)",
			},
		},
		{
			name: "manifest with entry",
			input: "Manifest-Version: 1.0\r\n" +
				"\r\n" +
				"Name: com/example/test.class\r\n" +
				"SHA-256-Digest: ABCDEF1234567890\r\n" +
				"\r\n",
			wantMain: map[string]string{
				"Manifest-Version": "1.0",
			},
			wantEntry: []map[string]string{{
				"Name":           "com/example/test.class",
				"SHA-256-Digest": "ABCDEF1234567890",
			}},
		},
		{
			name: "manifest with continuation",
			input: "Manifest-Version: 1.0\r\n" +
				"Very-Long-Name: This is a very long value that should be \r\n" +
				" continued on the next line\r\n" +
				"\r\n",
			wantMain: map[string]string{
				"Manifest-Version": "1.0",
				"Very-Long-Name":   "This is a very long value that should be continued on the next line",
			},
		},
		{
			name: "manifest with multiple entries",
			input: "Manifest-Version: 1.0\r\n" +
				"\r\n" +
				"Name: file1.class\r\n" +
				"SHA-256-Digest: ABC\r\n" +
				"\r\n" +
				"Name: file2.class\r\n" +
				"SHA-256-Digest: DEF\r\n" +
				"\r\n",
			wantMain: map[string]string{
				"Manifest-Version": "1.0",
			},
			wantEntry: []map[string]string{
				{
					"Name":           "file1.class",
					"SHA-256-Digest": "ABC",
				},
				{
					"Name":           "file2.class",
					"SHA-256-Digest": "DEF",
				},
			},
		},
		{
			name: "manifest with different line endings",
			input: "Manifest-Version: 1.0\n" +
				"Created-By: test\r" +
				"Build-Jdk: 11\r\n" +
				"\n",
			wantMain: map[string]string{
				"Manifest-Version": "1.0",
				"Created-By":       "test",
				"Build-Jdk":        "11",
			},
		},
		{
			name: "invalid manifest - no colon",
			input: "Manifest-Version: 1.0\r\n" +
				"Invalid Line\r\n" +
				"\r\n",
			wantErr: true,
		},
		{
			name: "invalid manifest - duplicate attribute",
			input: "Manifest-Version: 1.0\r\n" +
				"Created-By: test1\r\n" +
				"Created-By: test2\r\n" +
				"\r\n",
			wantErr: true,
		},
		{
			name: "invalid manifest - invalid name character",
			input: "Manifest-Version: 1.0\r\n" +
				"Invalid@Name: value\r\n" +
				"\r\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := strings.NewReader(tt.input)
			got, err := ParseManifest(r)

			if (err != nil) != tt.wantErr {
				t.Errorf("ParseManifest() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}

			if diff := cmp.Diff(got.MainSection.attributes, tt.wantMain); diff != "" {
				t.Errorf("Main section differs: (-got,+want)\n%s", diff)
			}

			var sections []map[string]string
			for _, section := range got.EntrySections {
				sections = append(sections, section.attributes)
			}
			if diff := cmp.Diff(sections, tt.wantEntry); diff != "" {
				t.Errorf("Entry sections differ: (-got,+want)\n%s", diff)
			}
		})
	}
}

func TestParseManifestOrder(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		wantMainOrder []string
		wantErr       bool
	}{
		{
			name: "main attributes order",
			input: "Manifest-Version: 1.0\r\n" +
				"Created-By: test\r\n" +
				"Built-By: user\r\n" +
				"\r\n",
			wantMainOrder: []string{
				"Manifest-Version",
				"Created-By",
				"Built-By",
			},
		},
		{
			name: "manifest version required first",
			input: "Created-By: test\r\n" +
				"Manifest-Version: 1.0\r\n" +
				"Built-By: user\r\n" +
				"\r\n",
			wantMainOrder: []string{
				"Created-By",
				"Manifest-Version",
				"Built-By",
			},
		},
		{
			name: "with continuation line order",
			input: "Manifest-Version: 1.0\r\n" +
				"Long-Attribute: This is a very long value that should \r\n" +
				" be continued on the next line\r\n" +
				"Short-Attribute: value\r\n" +
				"\r\n",
			wantMainOrder: []string{
				"Manifest-Version",
				"Long-Attribute",
				"Short-Attribute",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := strings.NewReader(tt.input)
			got, err := ParseManifest(r)

			if (err != nil) != tt.wantErr {
				t.Errorf("ParseManifest() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}

			// Check main section order
			if len(got.MainSection.Names) != len(tt.wantMainOrder) {
				t.Errorf("Main section order length = %d, want %d",
					len(got.MainSection.Names), len(tt.wantMainOrder))
			}
			for i, name := range tt.wantMainOrder {
				if got.MainSection.Names[i] != name {
					t.Errorf("Main section order[%d] = %s, want %s",
						i, got.MainSection.Names[i], name)
				}
			}
		})
	}
}

func TestWriteManifestOrder(t *testing.T) {
	tests := []struct {
		name     string
		manifest *Manifest
		want     string
	}{
		{
			name: "write ordered attributes",
			manifest: func() *Manifest {
				m := NewManifest()
				m.MainSection.Set("Manifest-Version", "1.0")
				m.MainSection.Set("Created-By", "test")
				m.MainSection.Set("Built-By", "user")
				return m
			}(),
			want: "Manifest-Version: 1.0\r\n" +
				"Created-By: test\r\n" +
				"Built-By: user\r\n" +
				"\r\n",
		},
		{
			name: "write with continuation lines",
			manifest: func() *Manifest {
				m := NewManifest()
				m.MainSection.Set("Manifest-Version", "1.0")
				m.MainSection.Set("Long-Attribute",
					"This is a very long value that should be continued on the next line")
				return m
			}(),
			want: "Manifest-Version: 1.0\r\n" +
				"Long-Attribute: This is a very long value that should be continued on \r\n" +
				" the next line\r\n" +
				"\r\n",
		},
		{
			name: "write with continuation lines without spaces",
			manifest: func() *Manifest {
				m := NewManifest()
				m.MainSection.Set("Manifest-Version", "1.0")
				m.MainSection.Set("Long-Attribute", "200aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
				return m
			}(),
			want: "Manifest-Version: 1.0\r\n" +
				"Long-Attribute: 200aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\n" +
				" aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\n" +
				" aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\n" +
				" aaaaa\r\n" +
				"\r\n",
		},
		{
			name: "write multiple sections",
			manifest: func() *Manifest {
				m := NewManifest()
				m.MainSection.Set("Manifest-Version", "1.0")

				section := NewSection()
				section.Set("Name", "test.class")
				section.Set("SHA-256-Digest", "ABC")
				m.EntrySections = append(m.EntrySections, section)
				return m
			}(),
			want: "Manifest-Version: 1.0\r\n" +
				"\r\n" +
				"Name: test.class\r\n" +
				"SHA-256-Digest: ABC\r\n" +
				"\r\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := WriteManifest(&buf, tt.manifest)
			if err != nil {
				t.Errorf("WriteManifest() error = %v", err)
				return
			}

			got := buf.String()
			if got != tt.want {
				t.Errorf("WriteManifest() =\n%q\nwant:\n%q", got, tt.want)
			}
		})
	}
}

func TestSectionAttributeNamesAreCaseInsensitive(t *testing.T) {
	section := NewSection()
	section.Set("Build-Os", "Linux")

	if got, ok := section.Get("Build-OS"); !ok || got != "Linux" {
		t.Fatalf("Get(Build-OS) = %q, %v; want Linux, true", got, ok)
	}

	section.Set("BUILD-OS", "Darwin")
	if got, ok := section.Get("Build-Os"); !ok || got != "Darwin" {
		t.Fatalf("Get(Build-Os) after Set(BUILD-OS) = %q, %v; want Darwin, true", got, ok)
	}
	if diff := cmp.Diff([]string{"Build-Os"}, section.Names); diff != "" {
		t.Fatalf("Names differ after case-insensitive update (-want,+got):\n%s", diff)
	}

	section.Delete("build-os")
	if _, ok := section.Get("Build-Os"); ok {
		t.Fatal("Get(Build-Os) after Delete(build-os) succeeded; want deleted")
	}
	if len(section.Names) != 0 {
		t.Fatalf("Names after Delete(build-os) = %v, want empty", section.Names)
	}
}

func TestParseManifestRejectsCaseInsensitiveDuplicateAttributes(t *testing.T) {
	input := "Manifest-Version: 1.0\r\n" +
		"Build-Os: Linux\r\n" +
		"BUILD-OS: Darwin\r\n" +
		"\r\n"

	if _, err := ParseManifest(strings.NewReader(input)); err == nil {
		t.Fatal("ParseManifest() error = nil, want duplicate attribute error")
	}
}

func TestWriteManifestUTF8ContinuationLines(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
		want  string
	}{
		{
			name:  "MultibyteUTF8Boundary",
			key:   "Bundle-Vendor",
			value: strings.Repeat("a", 55) + "日本語日本語",
			want: "Manifest-Version: 1.0\r\n" +
				"Bundle-Vendor: " + strings.Repeat("a", 55) + "\r\n" +
				" 日本語日本語\r\n" +
				"\r\n",
		},
		{
			name:  "FourByteRuneAcrossContinuationBoundary",
			key:   "X",
			value: strings.Repeat("a", 67) + "😀😀" + strings.Repeat("b", 61) + "😀",
			want: "Manifest-Version: 1.0\r\n" +
				"X: " + strings.Repeat("a", 67) + "\r\n" +
				" 😀😀" + strings.Repeat("b", 61) + "\r\n" +
				" 😀\r\n" +
				"\r\n",
		},
		{
			name:  "LongHeaderBeforeMultibyteUTF8",
			key:   strings.Repeat("A", 68),
			value: "日本語",
			want: "Manifest-Version: 1.0\r\n" +
				strings.Repeat("A", 68) + ": \r\n" +
				" 日本語\r\n" +
				"\r\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewManifest()
			m.MainSection.Set("Manifest-Version", "1.0")
			m.MainSection.Set(tt.key, tt.value)
			var buf bytes.Buffer
			if err := WriteManifest(&buf, m); err != nil {
				t.Fatalf("WriteManifest() error = %v", err)
			}
			got := buf.String()
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("WriteManifest() mismatch (-want +got):\n%s", diff)
			}
			for _, line := range strings.Split(got, "\r\n") {
				if len(line) > 72 {
					t.Errorf("line exceeds 72 bytes (%d): %q", len(line), line)
				}
				if !utf8.ValidString(line) {
					t.Errorf("line contains invalid UTF-8: %q", line)
				}
			}
			parsed, err := ParseManifest(strings.NewReader(got))
			if err != nil {
				t.Fatalf("ParseManifest() round-trip error = %v", err)
			}
			gotVal, ok := parsed.MainSection.Get(tt.key)
			if !ok || gotVal != tt.value {
				t.Errorf("round-trip %s = %q (%v), want %q", tt.key, gotVal, ok, tt.value)
			}
		})
	}
}

func TestWriteManifestInvalidUTF8Terminates(t *testing.T) {
	m := NewManifest()
	m.MainSection.Set("Manifest-Version", "1.0")
	m.MainSection.Set("Raw", strings.Repeat("\x80", 150))
	var buf bytes.Buffer
	if err := WriteManifest(&buf, m); err != nil {
		t.Fatalf("WriteManifest() error = %v", err)
	}
	for _, line := range strings.Split(buf.String(), "\r\n") {
		if len(line) > 72 {
			t.Errorf("line exceeds 72 bytes (%d)", len(line))
		}
	}
}
