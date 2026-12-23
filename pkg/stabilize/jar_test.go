// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package stabilize

import (
	"archive/zip"
	"bytes"
	"io"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/oss-rebuild/internal/textwrap"
	"github.com/google/oss-rebuild/pkg/archive"
)

func TestStableJARBuildMetadata(t *testing.T) {
	testCases := []struct {
		test     string
		input    []*archive.ZipEntry
		expected []*archive.ZipEntry
	}{
		{
			test: "non_manifest_file",
			input: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "src/main/java/App.class"}, Body: []byte("class content")},
			},
			expected: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "src/main/java/App.class"}, Body: []byte("class content")},
			},
		},
		{
			test: "simple_manifest",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\nCreated-By: Maven\r\nBuild-Jdk: 11.0.12\r\n\r\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\n"),
				},
			},
		},
		{
			test: "complex_manifest_with_sections",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\nCreated-By: Maven\r\nBuild-Jdk: 11.0.12\r\n\r\nName: org/example/\r\nImplementation-Title: Example\r\n\r\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\nName: org/example/\r\nImplementation-Title: Example\r\n\r\n"),
				},
			},
		},
		{
			test: "keep_metadata_in_entries",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\nName: org/example/\r\nCreated-By: Maven\r\n\r\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\nName: org/example/\r\nCreated-By: Maven\r\n\r\n"),
				},
			},
		},
		{
			test: "multiple_files_with_manifest",
			input: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"}, Body: []byte("Manifest-Version: 1.0\r\nBuild-Jdk: 11.0.12\r\nBuild-Time: 2024-01-22\r\n\r\n")},
				{FileHeader: &zip.FileHeader{Name: "com/example/Main.class"}, Body: []byte("class data")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/maven/project.properties"}, Body: []byte("version=1.0.0")},
			},
			expected: []*archive.ZipEntry{
				{FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"}, Body: []byte("Manifest-Version: 1.0\r\n\r\n")},
				{FileHeader: &zip.FileHeader{Name: "com/example/Main.class"}, Body: []byte("class data")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/maven/project.properties"}, Body: []byte("version=1.0.0")},
			},
		},
		{
			test: "build_metadata_attribute_names_are_case_insensitive",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte("Manifest-Version: 1.0\r\n" +
						"Build-Os: Linux\r\n" +
						"Scm-Revision: abcdef\r\n" +
						"Implementation-Title: Test Project\r\n\r\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\nImplementation-Title: Test Project\r\n\r\n"),
				},
			},
		},
		{
			test: "all_build_metadata_attributes",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n" +
							"Archiver-Version: 1.0\r\n" +
							"Bnd-LastModified: 1671890378000\r\n" +
							"Build-Jdk: 11.0.12\r\n" +
							"Build-Jdk-Spec: 11\r\n" +
							"Build-Number: 123\r\n" +
							"Build-Time: 2024-01-22\r\n" +
							"Built-By: jenkins\r\n" +
							"Built-Date: 2024-01-22\r\n" +
							"Built-Host: build-server\r\n" +
							"Built-OS: Linux\r\n" +
							"Created-By: Maven\r\n" +
							"Hudson-Build-Number: 456\r\n" +
							"Implementation-Build-Date: 2024-01-22\r\n" +
							"Implementation-Build-Java-Vendor: Oracle\r\n" +
							"Implementation-Build-Java-Version: 11.0.12\r\n" +
							"Implementation-Build: 789\r\n" +
							"Jenkins-Build-Number: 012\r\n" +
							"Originally-Created-By: Maven\r\n" +
							"Os-Version: Linux 5.15\r\n" +
							"SCM-Git-Branch: main\r\n" +
							"SCM-Revision: abcdef\r\n" +
							"SCM-Git-Commit-Dirty: false\r\n" +
							"SCM-Git-Commit-ID: abcdef123456\r\n" +
							"SCM-Git-Commit-Abbrev: abcdef\r\n" +
							"SCM-Git-Commit-Description: feat: new feature\r\n" +
							"SCM-Git-Commit-Timestamp: 1671890378\r\n" +
							"Source-Date-Epoch: 1671890378\r\n" +
							"X-Compile-Release-JDK: 8\r\n" +
							"Implementation-Title: Test Project\r\n" +
							"Implementation-Version: 1.0.0\r\n\r\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\nImplementation-Title: Test Project\r\nImplementation-Version: 1.0.0\r\n\r\n"),
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.test, func(t *testing.T) {
			// Create input zip
			var input bytes.Buffer
			{
				zw := zip.NewWriter(&input)
				for _, entry := range tc.input {
					orDie(entry.WriteTo(zw))
				}
				orDie(zw.Close())
			}

			// Process with stabilizer
			var output bytes.Buffer
			zr := must(zip.NewReader(bytes.NewReader(input.Bytes()), int64(input.Len())))
			err := StabilizeZip(zr, zip.NewWriter(&output), NewContext(archive.ZipFormat).WithStabilizers([]Stabilizer{StableJARBuildMetadata}))
			if err != nil {
				t.Fatalf("StabilizeZip(%v) = %v, want nil", tc.test, err)
			}

			// Check output
			var got []archive.ZipEntry
			{
				zr := must(zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())))
				for _, ent := range zr.File {
					got = append(got, archive.ZipEntry{FileHeader: &ent.FileHeader, Body: must(io.ReadAll(must(ent.Open())))})
				}
			}

			if len(got) != len(tc.expected) {
				t.Fatalf("StabilizeZip(%v) got %v entries, want %v", tc.test, len(got), len(tc.expected))
			}

			for i := range got {
				if !all(
					got[i].FileHeader.Name == tc.expected[i].FileHeader.Name,
					bytes.Equal(got[i].Body, tc.expected[i].Body),
				) {
					t.Errorf("Entry %d of %v:\r\ngot:  %+v\r\nwant: %+v", i, tc.test, string(got[i].Body), string(tc.expected[i].Body))
				}
			}
		})
	}
}

func TestStableOrderOfAttributeValues(t *testing.T) {
	testCases := []struct {
		test          string
		attributeName []string
		input         []*archive.ZipEntry
		expected      []*archive.ZipEntry
	}{
		{
			test:          "synthetic_example",
			attributeName: []string{"Export-Package"},
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Export-Package: c,\n a,b,d,\n e\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Export-Package: a,b,c,d,e\r\n\r\n"),
				},
			},
		},
		{
			test:          "single_attribute",
			attributeName: []string{"Provide-Capability"},
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte("Provide-Capability: " +
						"sling.servlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripting/sightly/testing/precompiled\";scriptEngine=rhino;scriptExtension=ecma;sling.servlet.selectors:List<String>=script," +
						"sling.servlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripting/sightly/testing/precompiled\";scriptEngine=rhino;scriptExtension=js;sling.servlet.selectors:List<String>=script," +
						"sling.servlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripting/sightly/testing/precompiled\";scriptEngine=htl;scriptExtension=html," +
						"sling.servlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripting/sightly/testing/precompiled/templates-access-control\";scriptEngine=htl;scriptExtension=html," +
						"sling.servlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripting/sightly/testing/precompiled/templates-access-control\";scriptEngine=htl;scriptExtension=html;sling.servlet.selectors:List<String>=\"partials,include\"\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte("Provide-Capability: " +
						"scriptEngine=htl;scriptExtension=html;sling.servlet;\r\n sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripting/si\r\n ghtly/testing/precompiled\"," +
						"scriptEngine=rhino;scriptExtension=ecma;slin\r\n g.servlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/sc\r\n ripting/sightly/testing/precompiled\";sling.servlet.selectors:List<Strin\r\n g>=script," +
						"scriptEngine=rhino;scriptExtension=js;sling.servlet;sling.ser\r\n vlet.resourceTypes:List<String>=\"org/apache/sling/scripting/sightly/tes\r\n ting/precompiled\";sling.servlet.selectors:List<String>=script," +
						"scriptEng\r\n ine=htl;scriptExtension=html;sling.servlet;sling.servlet.resourceTypes:\r\n List<String>=\"org/apache/sling/scripting/sightly/testing/precompiled/te\r\n mplates-access-control\"," +
						"scriptEngine=htl;scriptExtension=html;sling.ser\r\n vlet;sling.servlet.resourceTypes:List<String>=\"org/apache/sling/scripti\r\n ng/sightly/testing/precompiled/templates-access-control\";sling.servlet.\r\n selectors:List<String>=\"partials,include\"\r\n\r\n"),
				},
			},
		},
		{
			test:          "multiple_attributes",
			attributeName: []string{"Export-Package", "Include-Resource"},
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Export-Package: org.slf4j.ext;version=\"2.0.6\";uses:=\"org.slf4j\",\n" +
							" org.slf4j.agent;version=\"2.0.6\",\n" +
							" org.slf4j.instrumentation;uses:=javassist;version=\"2.0.6\",\n" +
							" org.slf4j.cal10n;version=\"2.0.6\";uses:=\"ch.qos.cal10n,org.slf4j,org.slf4j.ext\",\n" +
							" org.slf4j.profiler;version=\"2.0.6\";uses:=\"org.slf4j\"\n" +
							"Include-Resource: META-INF/NOTICE=NOTICE,META-INF/LICENSE=LICENSE\n" +
							"Private-Package: org.apache.shiro.util,\n" +
							" org.apache.shiro.ldap,\n" +
							" org.apache.shiro.authc.credential,\n" +
							" org.apache.shiro.authc,\n" +
							" org.apache.shiro.authc.pam,\n" +
							" org.apache.shiro.subject,\n" +
							" org.apache.shiro.subject.support,\n" +
							" org.apache.shiro.dao,\n" +
							" org.apache.shiro,\n" +
							" org.apache.shiro.aop,\n" +
							" org.apache.shiro.env,\n" +
							" org.apache.shiro.mgt,\n" +
							" org.apache.shiro.ini,\n" +
							" org.apache.shiro.jndi,\n" +
							" org.apache.shiro.concurrent,\n" +
							" org.apache.shiro.authz,\n" +
							" org.apache.shiro.authz.annotation,\n" +
							" org.apache.shiro.authz.aop,\n" +
							" org.apache.shiro.authz.permission,\n" +
							" org.apache.shiro.realm,\n" +
							" org.apache.shiro.realm.ldap,\n" +
							" org.apache.shiro.realm.activedirectory,\n" +
							" org.apache.shiro.realm.jdbc,\n" +
							" org.apache.shiro.realm.jndi,\n" +
							" org.apache.shiro.realm.text,\n" +
							" org.apache.shiro.session,\n" +
							" org.apache.shiro.session.mgt,\n" +
							" org.apache.shiro.session.mgt.eis\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Export-Package: " +
							"org.slf4j.agent;version=\"2.0.6\"," +
							"org.slf4j.cal10n;uses:=\"\r\n ch.qos.cal10n,org.slf4j," +
							"org.slf4j.ext\";version=\"2.0.6\"," +
							"org.slf4j.ext;us\r\n es:=\"org.slf4j\";version=\"2.0.6\"," +
							"org.slf4j.instrumentation;uses:=javassi\r\n st;version=\"2.0.6\"," +
							"org.slf4j.profiler;uses:=\"org.slf4j\";version=\"2.0.6\"\r\n" +
							"Include-Resource: META-INF/LICENSE=LICENSE,META-INF/NOTICE=NOTICE\r\n" +
							"Private-Package: org.apache.shiro," +
							"org.apache.shiro.aop," +
							"org.apache.shiro.\r\n authc," +
							"org.apache.shiro.authc.credential," +
							"org.apache.shiro.authc.pam," +
							"org.\r\n apache.shiro.authz," +
							"org.apache.shiro.authz.annotation," +
							"org.apache.shiro.a\r\n uthz.aop," +
							"org.apache.shiro.authz.permission," +
							"org.apache.shiro.concurrent,\r\n " +
							"org.apache.shiro.dao," +
							"org.apache.shiro.env," +
							"org.apache.shiro.ini," +
							"org.apac\r\n he.shiro.jndi," +
							"org.apache.shiro.ldap," +
							"org.apache.shiro.mgt," +
							"org.apache.shi\r\n ro.realm," +
							"org.apache.shiro.realm.activedirectory," +
							"org.apache.shiro.realm.\r\n jdbc," +
							"org.apache.shiro.realm.jndi," +
							"org.apache.shiro.realm.ldap," +
							"org.apache\r\n .shiro.realm.text," +
							"org.apache.shiro.session," +
							"org.apache.shiro.session.mgt\r\n ," +
							"org.apache.shiro.session.mgt.eis," +
							"org.apache.shiro.subject," +
							"org.apache.s\r\n hiro.subject.support," +
							"org.apache.shiro.util\r\n\r\n",
					),
				},
			},
		},
		{
			test:          "synthetic_ordering_within_values",
			attributeName: []string{"Export-Package"},
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Export-Package: c2=\"a,b\";a2;b2,a1=\"1234\";c1;b1\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Export-Package: a1=\"1234\";b1;c1,a2;b2;c2=\"a,b\"\r\n\r\n"),
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.test, func(t *testing.T) {
			// Create input zip
			var input bytes.Buffer
			{
				zw := zip.NewWriter(&input)
				for _, entry := range tc.input {
					orDie(entry.WriteTo(zw))
				}
				orDie(zw.Close())
			}
			// Process with stabilizer
			var output bytes.Buffer
			zr := must(zip.NewReader(bytes.NewReader(input.Bytes()), int64(input.Len())))
			err := StabilizeZip(zr, zip.NewWriter(&output), NewContext(archive.ZipFormat).WithStabilizers([]Stabilizer{StableJAROrderOfAttributeValues}))
			if err != nil {
				t.Fatalf("StabilizeZip(%v) = %v, want nil", tc.test, err)
			}
			// Check output
			zr = must(zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())))
			for i, ent := range zr.File {
				if ent.Name != tc.expected[i].Name {
					t.Errorf("%v: ZipEntry[%d].Name got %v, want %v", tc.test, i, ent.Name, tc.expected[i].Name)
				} else if diff := cmp.Diff(string(tc.expected[i].Body), string(must(io.ReadAll(must(ent.Open()))))); diff != "" {
					t.Errorf("ZipEntry[%d].Body mismatch (-want +got):\n%s", i, diff)
				}
			}
		})
	}
}

func TestStableGitProperties(t *testing.T) {
	testCases := []struct {
		test     string
		input    []*archive.ZipEntry
		expected []*archive.ZipEntry
	}{
		{
			test: "delete_git_properties",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Built-By: root\r\n\r\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "git.properties"},
					Body:       []byte("git.build.user.email=foo@bar.baz\r\ngit.build.user.name=foo bar\r\n\r\n"),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Built-By: root\r\n\r\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "git.properties"},
					Body:       []byte{},
				},
			},
		},
		{
			test: "delete_git_json",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Built-By: root\r\n\r\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "git.json"},
					Body: []byte(textwrap.Dedent(`
						{
							"git.branch": "master",
							"git.commit.id.abbrev": "e646d22",
							"git.commit.id.describe": "e646d22",
							"git.total.commit.count": "1"
						}`)),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Built-By: root\r\n\r\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "git.json"},
					Body:       []byte("{}"),
				},
			},
		},
		{
			test: "delete_git_json_from_custom_location",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Built-By: root\r\n\r\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "classes/foo"},
					Body:       []byte("bar"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "classes/git.json"},
					Body: []byte(textwrap.Dedent(`
						{
							"git.branch": "main",
							"git.build.host": "ort",
							"git.build.user.email": xmlchai@maven",
							"git.build.user.name": "XMLChai Maven",
							"git.build.version": "0.1.0",
							"git.closest.tag.commit.count": "0",
							"git.closest.tag.name": "v1_0_1",
							"git.commit.author.time": "2022-01-06T10:16:03Z",
							"git.commit.committer.time": "2022-01-06T10:16:03Z",
							"git.commit.id": "b8b0e095af45ed8b3212b934ce46f2dcb54fdea6",
							"git.commit.id.abbrev": "b8b0e09",
							"git.commit.id.describe": "v1_0_1",
							"git.commit.id.describe-short": "v1_0_1",
							"git.commit.message.full": "0.1.0 release",
							"git.commit.message.short": "0.1.0 release",
							"git.commit.time": "2022-01-06T10:16:03Z",
							"git.commit.user.email": "xmlchai@maven",
							"git.commit.user.name": "XMLChai Maven",
							"git.dirty": "false",
							"git.local.branch.ahead": "5",
							"git.local.branch.behind": "0",
							"git.remote.origin.url": "https://github.com/jrivard/chaixml",
							"git.tags": "v1_0_1",
							"git.total.commit.count": "8"
						}`)),
				},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Built-By: root\r\n\r\n"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "classes/foo"},
					Body:       []byte("bar"),
				},
				{
					FileHeader: &zip.FileHeader{Name: "classes/git.json"},
					Body:       []byte("{}"),
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.test, func(t *testing.T) {
			// Create input zip
			var input bytes.Buffer
			{
				zw := zip.NewWriter(&input)
				for _, entry := range tc.input {
					orDie(entry.WriteTo(zw))
				}
				orDie(zw.Close())
			}

			// Process with stabilizer
			var output bytes.Buffer
			zr := must(zip.NewReader(bytes.NewReader(input.Bytes()), int64(input.Len())))
			err := StabilizeZip(zr, zip.NewWriter(&output), NewContext(archive.ZipFormat).WithStabilizers([]Stabilizer{StableGitProperties}))
			if err != nil {
				t.Fatalf("StabilizeZip(%v) = %v, want nil", tc.test, err)
			}

			// Check output
			var got []archive.ZipEntry
			{
				zr := must(zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())))
				for _, ent := range zr.File {
					got = append(got, archive.ZipEntry{FileHeader: &ent.FileHeader, Body: must(io.ReadAll(must(ent.Open())))})
				}
			}

			if len(got) != len(tc.expected) {
				t.Fatalf("StabilizeZip(%v) got %v entries, want %v", tc.test, len(got), len(tc.expected))
			}

			for i := range got {
				if !all(
					got[i].FileHeader.Name == tc.expected[i].FileHeader.Name,
					bytes.Equal(got[i].Body, tc.expected[i].Body),
				) {
					t.Errorf("Entry %d of %v:\r\ngot:  %+v\r\nwant: %+v", i, tc.test, got[i], tc.expected[i])
				}
			}
		})
	}
}

func TestStableMavenPomProperties(t *testing.T) {
	const pomPath = "META-INF/maven/com.example/foo/pom.properties"
	for _, tc := range []struct {
		test     string
		input    []*archive.ZipEntry
		expected []*archive.ZipEntry
	}{
		{
			test:     "strips_generated_and_date_comments",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Generated by Maven\n#Wed Feb 21 15:54:16 IST 2018\nversion=1.0.0\ngroupId=com.example\nartifactId=foo\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.0.0\ngroupId=com.example\nartifactId=foo\n")}},
		},
		{
			test:     "strips_generated_by_apache_maven_and_date",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Generated by Apache Maven\n#Wed Feb 21 15:54:16 IST 2018\nversion=1.0.0\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.0.0\n")}},
		},
		{
			test:     "strips_created_by_apache_maven_and_date",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Created by Apache Maven 3.5.0\r\n#Tue Oct 17 08:53:20 MDT 2017\r\nversion=1.11\r\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.11\n")}},
		},
		{
			test:     "strips_created_by_apache_maven_without_date",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Created by Apache Maven 3.6.1\nversion=3.2.1\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=3.2.1\n")}},
		},
		{
			test:     "strips_created_by_apache_maven_without_version",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Created by Apache Maven\nversion=1.0.0\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.0.0\n")}},
		},
		{
			test:     "handles_crlf_line_endings",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Generated by Maven\r\n#Wed Feb 21 15:54:16 IST 2018\r\nversion=1.0.0\r\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.0.0\n")}},
		},
		{
			test:     "normalizes_crlf_without_header",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("artifactId=foo\r\ngroupId=com.example\r\nversion=1.0.0\r\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("artifactId=foo\ngroupId=com.example\nversion=1.0.0\n")}},
		},
		{
			test:     "ignores_pom_properties_outside_META_INF_maven",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: "classes/pom.properties"}, Body: []byte("#Generated by Maven\n#Wed Feb 21 15:54:16 IST 2018\nversion=1.0.0\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: "classes/pom.properties"}, Body: []byte("#Generated by Maven\n#Wed Feb 21 15:54:16 IST 2018\nversion=1.0.0\n")}},
		},
		{
			test:     "ignores_non_pom_properties_files",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: "META-INF/maven/com.example/foo/other.properties"}, Body: []byte("#A comment\nkey=value\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: "META-INF/maven/com.example/foo/other.properties"}, Body: []byte("#A comment\nkey=value\n")}},
		},
		{
			test:     "no_leading_comments_is_a_noop",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.0.0\ngroupId=com.example\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("version=1.0.0\ngroupId=com.example\n")}},
		},
		{
			test:     "leaves_unexpected_leading_comments_alone",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Some other comment\n#Another\nversion=1.0.0\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Some other comment\n#Another\nversion=1.0.0\n")}},
		},
		{
			test:     "leaves_generated_header_without_date_alone",
			input:    []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Generated by Maven\nversion=1.0.0\n")}},
			expected: []*archive.ZipEntry{{FileHeader: &zip.FileHeader{Name: pomPath}, Body: []byte("#Generated by Maven\nversion=1.0.0\n")}},
		},
	} {
		t.Run(tc.test, func(t *testing.T) {
			var input bytes.Buffer
			{
				zw := zip.NewWriter(&input)
				for _, entry := range tc.input {
					orDie(entry.WriteTo(zw))
				}
				orDie(zw.Close())
			}

			var output bytes.Buffer
			zr := must(zip.NewReader(bytes.NewReader(input.Bytes()), int64(input.Len())))
			err := StabilizeZip(zr, zip.NewWriter(&output), NewContext(archive.ZipFormat).WithStabilizers([]Stabilizer{StableMavenPomProperties}))
			if err != nil {
				t.Fatalf("StabilizeZip(%v) = %v, want nil", tc.test, err)
			}

			var got []archive.ZipEntry
			{
				zr := must(zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())))
				for _, ent := range zr.File {
					got = append(got, archive.ZipEntry{FileHeader: &ent.FileHeader, Body: must(io.ReadAll(must(ent.Open())))})
				}
			}

			if len(got) != len(tc.expected) {
				t.Fatalf("StabilizeZip(%v) got %v entries, want %v", tc.test, len(got), len(tc.expected))
			}
			for i := range got {
				if !all(
					got[i].FileHeader.Name == tc.expected[i].FileHeader.Name,
					bytes.Equal(got[i].Body, tc.expected[i].Body),
				) {
					t.Errorf("Entry %d of %v:\r\ngot:  %+v\r\nwant: %+v", i, tc.test, got[i], tc.expected[i])
				}
			}
		})
	}
}

func TestStableJarSignature(t *testing.T) {
	testCases := []struct {
		test     string
		input    []*archive.ZipEntry
		expected []*archive.ZipEntry
	}{
		{
			test: "unsigned_no_op",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\nName: org/example/\r\nSHA-256-Digest: abc=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "com/example/App.class"}, Body: []byte("class")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\nName: org/example/\r\nSHA-256-Digest: abc=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "com/example/App.class"}, Body: []byte("class")},
			},
		},
		{
			test: "pure_signed_drops_all",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: com/example/App.class\r\n" +
							"SHA-256-Digest: aaa=\r\n\r\n" +
							"Name: com/example/Other.class\r\n" +
							"SHA-256-Digest: bbb=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "META-INF/ECLIPSE_.SF"}, Body: []byte("sig manifest")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/ECLIPSE_.RSA"}, Body: []byte("sig block")},
				{FileHeader: &zip.FileHeader{Name: "com/example/App.class"}, Body: []byte("a")},
				{FileHeader: &zip.FileHeader{Name: "com/example/Other.class"}, Body: []byte("b")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "com/example/App.class"}, Body: []byte("a")},
				{FileHeader: &zip.FileHeader{Name: "com/example/Other.class"}, Body: []byte("b")},
			},
		},
		{
			test: "multiple_signers",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: com/example/App.class\r\n" +
							"SHA-256-Digest: aaa=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIGNER1.SF"}, Body: []byte("a")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIGNER1.RSA"}, Body: []byte("b")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIGNER2.SF"}, Body: []byte("c")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIGNER2.DSA"}, Body: []byte("d")},
				{FileHeader: &zip.FileHeader{Name: "com/example/App.class"}, Body: []byte("x")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "com/example/App.class"}, Body: []byte("x")},
			},
		},
		{
			test: "hybrid_section_preserves_non_digest_attrs",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: com/example/PureSig.class\r\n" +
							"SHA-256-Digest: aaa=\r\n\r\n" +
							"Name: org/example/\r\n" +
							"Sealed: true\r\n" +
							"SHA-256-Digest: bbb=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIG.SF"}, Body: []byte("s")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIG.RSA"}, Body: []byte("r")},
				{FileHeader: &zip.FileHeader{Name: "com/example/PureSig.class"}, Body: []byte("a")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: org/example/\r\nSealed: true\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "com/example/PureSig.class"}, Body: []byte("a")},
			},
		},
		{
			test: "ec_extension_dropped",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: a/B.class\r\nSHA-256-Digest: x=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIG.SF"}, Body: []byte("s")},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIG.EC"}, Body: []byte("ec")},
				{FileHeader: &zip.FileHeader{Name: "a/B.class"}, Body: []byte("b")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "a/B.class"}, Body: []byte("b")},
			},
		},
		{
			test: "multiple_digest_algorithms",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: a/B.class\r\n" +
							"SHA-1-Digest: aaa=\r\n" +
							"SHA-256-Digest: bbb=\r\n" +
							"SHA-512-Digest: ccc=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIG.SF"}, Body: []byte("s")},
				{FileHeader: &zip.FileHeader{Name: "a/B.class"}, Body: []byte("b")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "a/B.class"}, Body: []byte("b")},
			},
		},
		{
			test: "legacy_sha1_and_sha_digest_dropped",
			input: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body: []byte(
						"Manifest-Version: 1.0\r\n\r\n" +
							"Name: a/B.class\r\nSHA1-Digest: aaa=\r\n\r\n" +
							"Name: a/C.class\r\nSHA-Digest: bbb=\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "META-INF/SIG.SF"}, Body: []byte("s")},
				{FileHeader: &zip.FileHeader{Name: "a/B.class"}, Body: []byte("b")},
				{FileHeader: &zip.FileHeader{Name: "a/C.class"}, Body: []byte("c")},
			},
			expected: []*archive.ZipEntry{
				{
					FileHeader: &zip.FileHeader{Name: "META-INF/MANIFEST.MF"},
					Body:       []byte("Manifest-Version: 1.0\r\n\r\n"),
				},
				{FileHeader: &zip.FileHeader{Name: "a/B.class"}, Body: []byte("b")},
				{FileHeader: &zip.FileHeader{Name: "a/C.class"}, Body: []byte("c")},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.test, func(t *testing.T) {
			var input bytes.Buffer
			{
				zw := zip.NewWriter(&input)
				for _, entry := range tc.input {
					orDie(entry.WriteTo(zw))
				}
				orDie(zw.Close())
			}

			var output bytes.Buffer
			zr := must(zip.NewReader(bytes.NewReader(input.Bytes()), int64(input.Len())))
			err := StabilizeZip(zr, zip.NewWriter(&output), NewContext(archive.ZipFormat).WithStabilizers([]Stabilizer{StableJarSignature}))
			if err != nil {
				t.Fatalf("StabilizeZip(%v) = %v, want nil", tc.test, err)
			}

			var got []archive.ZipEntry
			{
				zr := must(zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())))
				for _, ent := range zr.File {
					got = append(got, archive.ZipEntry{FileHeader: &ent.FileHeader, Body: must(io.ReadAll(must(ent.Open())))})
				}
			}

			if len(got) != len(tc.expected) {
				var gotNames, wantNames []string
				for _, g := range got {
					gotNames = append(gotNames, g.FileHeader.Name)
				}
				for _, e := range tc.expected {
					wantNames = append(wantNames, e.FileHeader.Name)
				}
				t.Fatalf("StabilizeZip(%v) got %d entries %v, want %d %v", tc.test, len(got), gotNames, len(tc.expected), wantNames)
			}
			for i := range got {
				if got[i].FileHeader.Name != tc.expected[i].FileHeader.Name {
					t.Errorf("Entry %d name: got %q want %q", i, got[i].FileHeader.Name, tc.expected[i].FileHeader.Name)
				}
				if diff := cmp.Diff(string(tc.expected[i].Body), string(got[i].Body)); diff != "" {
					t.Errorf("Entry %d (%s) body mismatch (-want +got):\n%s", i, got[i].FileHeader.Name, diff)
				}
			}
		})
	}
}
