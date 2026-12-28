// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	gcs "cloud.google.com/go/storage"
	"github.com/fatih/color"
	"github.com/google/oss-rebuild/internal/iterx"
	"github.com/google/oss-rebuild/internal/marquee"
	"github.com/google/oss-rebuild/pkg/attestation"
	"github.com/google/oss-rebuild/pkg/kmsdsse"
	npmrb "github.com/google/oss-rebuild/pkg/rebuild/npm"
	"github.com/google/oss-rebuild/pkg/rebuild/rebuild"
	"github.com/pkg/errors"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	"github.com/spf13/cobra"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

var (
	output       = flag.String("output", "summary", "Output format [summary, bundle, payload, dockerfile, build, steps]")
	bucket       = flag.String("bucket", "google-rebuild-attestations", "GCS bucket from which to pull rebuild attestations")
	verify       = flag.Bool("verify", true, "whether to verify rebuild attestation signatures")
	verifyWith   = flag.String("verify-with", strings.Join([]string{ossRebuildKey.ID, ossRebuildLegacyKey.ID}, ","), "comma-separated list of key URIs used to verify rebuild attestation signatures")
	verifyOnline = flag.Bool("verify-online", false, "whether to always fetch --verify-with key contents, ignoring embedded contents")
)

var (
	yellow = color.New(color.FgYellow).SprintFunc()
	green  = color.New(color.FgGreen).SprintFunc()
	white  = color.New(color.FgWhite).SprintFunc()
)

var rootCmd = &cobra.Command{
	Use:   "oss-rebuild [subcommand]",
	Short: "A CLI tool for OSS Rebuild",
	Run: func(cmd *cobra.Command, args []string) {
		marquee.Spin(os.Stdout, logo)
		cmd.Help()
	},
}

func writeIndentedJson(out io.Writer, b []byte) error {
	var decoded any
	if err := json.NewDecoder(bytes.NewBuffer(b)).Decode(&decoded); err != nil {
		return errors.Wrap(err, "decoding json")
	}
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	if err := e.Encode(decoded); err != nil {
		return errors.Wrap(err, "encoding json")
	}
	return nil
}

// guessArtifact infers the artifact name from the target alone, without querying the registry.
func guessArtifact(t rebuild.Target) (string, error) {
	// TODO: Maybe use meta.GuessEcosystem? The downside is that's not hermetic.
	switch t.Ecosystem {
	case rebuild.CratesIO:
		return fmt.Sprintf("%s-%s.crate", t.Package, t.Version), nil
	case rebuild.PyPI:
		return fmt.Sprintf("%s-%s-py3-none-any.whl", strings.ReplaceAll(t.Package, "-", "_"), t.Version), nil
	case rebuild.NPM:
		return npmrb.ArtifactName(t), nil
	case rebuild.OCI:
		return "", errors.Errorf("%s artifact inference not implemented", t.Ecosystem)
	default:
		return "", errors.Errorf("Unsupported ecosystem: \"%s\"", t.Ecosystem)
	}
}

var getCmd = &cobra.Command{
	Use:   "get <ecosystem> <package> <version> [<artifact>] [-output=summary|bundle|payload|dockerfile|build|steps]",
	Short: "Get rebuild attestation for a specific artifact.",
	Long: `Get rebuild attestation for a specific ecosystem/package/version/artifact.
The ecosystem is one of npm, pypi, or cratesio. For npm the artifact is the <package>-<version>.tar.gz file. For pypi the artifact is the wheel file. For cratesio the artifact is the <package>-<version>.crate file.`,
	Args: cobra.MinimumNArgs(3),
	// Silence errors because we will print the error ourselves in main.
	SilenceErrors: true,
	// Don't show usage for every error.
	SilenceUsage: true,
	// RunE because we want errors to affect the return status.
	RunE: func(cmd *cobra.Command, args []string) error {
		printlnAll := func(all ...string) {
			fmt.Fprintln(cmd.OutOrStdout(), strings.Join(all, ""))
		}
		if len(args) > 4 {
			return errors.New("Too many arguments")
		}
		t := rebuild.Target{
			Ecosystem: rebuild.Ecosystem(args[0]),
			Package:   args[1],
			Version:   args[2],
		}
		if len(args) < 4 {
			artifact, err := guessArtifact(t)
			if err != nil {
				return err
			}
			t.Artifact = artifact
			fmt.Fprintln(cmd.OutOrStderr(), yellow("NOTE:"), white(fmt.Sprintf(" artifact is being inferred as \"%s\"", t.Artifact)))
		} else {
			t.Artifact = args[3]
		}
		var bundle *attestation.Bundle
		var bundleBytes []byte
		{
			ctx := cmd.Context()
			ctx = context.WithValue(ctx, rebuild.RunID, "")
			ctx = context.WithValue(ctx, rebuild.GCSClientOptionsID, []option.ClientOption{option.WithoutAuthentication()})
			attestations, err := rebuild.NewGCSStore(ctx, "gs://"+*bucket)
			if err != nil {
				return errors.Wrap(err, "initializing GCS store")
			}
			var verifiers []dsse.Verifier
			if !*verify {
				verifiers = append(verifiers, &trustAllVerifier{})
			} else {
				keysToAdd := slices.DeleteFunc(strings.Split(*verifyWith, ","), func(s string) bool { return s == "" })
				var keysAdded []string
				if !*verifyOnline {
					for _, key := range embeddedKeys {
						if !slices.Contains(keysToAdd, key.ID) {
							continue
						}
						verifiers = append(verifiers, &keyVerifier{key})
						keysAdded = append(keysAdded, key.ID)
					}
				}
				for _, uri := range keysToAdd {
					if slices.Contains(keysAdded, uri) {
						continue
					}
					switch {
					case strings.HasPrefix(uri, kmsV1API), strings.HasPrefix(uri, gcpKMSScheme):
						verifier, err := makeKMSVerifier(ctx, uri)
						if err != nil {
							return err
						}
						// Add verifiers for both new (gcpkms://) and legacy (https://) keyid formats
						verifiers = append(verifiers, verifier)
						legacyVerifier := kmsdsse.NewLegacyKeyIDVerifier(verifier.(*kmsdsse.CloudKMSSignerVerifier))
						verifiers = append(verifiers, legacyVerifier)
					default:
						return errors.Errorf("unsupported key URI: %s", uri)
					}
					keysAdded = append(keysAdded, uri)
				}
			}
			dsseVerifier, err := dsse.NewEnvelopeVerifier(verifiers...)
			if err != nil {
				return errors.Wrap(err, "creating EnvelopeVerifier")
			}
			r, err := attestations.Reader(ctx, rebuild.AttestationBundleAsset.For(t))
			if err != nil {
				return errors.Wrap(err, "creating attestation reader")
			}
			bundleBytes, err = io.ReadAll(r)
			if err != nil {
				return errors.Wrap(err, "creating attestation reader")
			}
			bundle, err = attestation.NewBundle(ctx, bundleBytes, dsseVerifier)
			if err != nil {
				return errors.Wrap(err, "creating bundle")
			}
		}
		switch *output {
		case "summary":
			rb, err := attestation.FilterForOne[attestation.RebuildAttestation](
				bundle,
				attestation.WithBuildType(attestation.BuildTypeRebuildV01))
			if err != nil {
				return err
			}
			ae, err := attestation.FilterForOne[attestation.ArtifactEquivalenceAttestation](
				bundle,
				attestation.WithBuildType(attestation.BuildTypeArtifactEquivalenceV01))
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStderr(), green("Rebuild found!"))
			pp := func(label string, value any) {
				printlnAll(yellow(label), ": ", white(value))
			}
			pp("Rebuilt at", "\""+rb.Predicate.RunDetails.BuildMetadata.FinishedOn.Format(time.RFC3339)+"\"")
			pp("Upstream target", ae.Predicate.BuildDefinition.ResolvedDependencies.UpstreamArtifact.Name)
			digest, err := json.Marshal(ae.Predicate.BuildDefinition.ResolvedDependencies.UpstreamArtifact.Digest)
			if err != nil {
				return errors.Wrap(err, "marshalling digest")
			}
			// TODO: Include the stabilizers that were used to match
			pp("Upstream target digest", string(digest))
			dockerfile := string(rb.Predicate.RunDetails.Byproducts.Dockerfile.Content)
			// Indent the dockerfile in a block string literal.
			pp("Dockerfile", "|-"+strings.Replace("\n"+dockerfile, "\n", "\n  ", -1))
		case "bundle":
			cmd.OutOrStdout().Write(bundleBytes)
		case "payload":
			encoder := json.NewEncoder(cmd.OutOrStdout())
			encoder.SetIndent("", "  ")
			for _, s := range bundle.Statements() {
				if err := encoder.Encode(s); err != nil {
					return errors.Wrap(err, "pprinting payload")
				}
			}
		case "dockerfile":
			rb, err := attestation.FilterForOne[attestation.RebuildAttestation](
				bundle,
				attestation.WithBuildType(attestation.BuildTypeRebuildV01))
			if err != nil {
				return err
			}
			dockerfile := rb.Predicate.RunDetails.Byproducts.Dockerfile
			if _, err := cmd.OutOrStdout().Write(dockerfile.Content); err != nil {
				return errors.Wrap(err, "writing dockerfile")
			}
		case "build":
			rb, err := attestation.FilterForOne[attestation.RebuildAttestation](
				bundle,
				attestation.WithBuildType(attestation.BuildTypeRebuildV01))
			if err != nil {
				return err
			}
			strategy := rb.Predicate.RunDetails.Byproducts.BuildStrategy
			if err := writeIndentedJson(cmd.OutOrStdout(), strategy.Content); err != nil {
				return errors.Wrap(err, "writing dockerfile")
			}
		case "steps":
			rb, err := attestation.FilterForOne[attestation.RebuildAttestation](
				bundle,
				attestation.WithBuildType(attestation.BuildTypeRebuildV01))
			if err != nil {
				return err
			}
			steps := rb.Predicate.RunDetails.Byproducts.BuildSteps
			if err := writeIndentedJson(cmd.OutOrStdout(), steps.Content); err != nil {
				return errors.Wrap(err, "writing dockerfile")
			}
		default:
			return errors.New("unsupported format: " + *output)
		}
		return nil
	},
}

var listCmd = &cobra.Command{
	Use:   "list <ecosystem> <package> [<version>]",
	Short: "List artifacts with rebuild attestations for a given query",
	Args:  cobra.MaximumNArgs(3),
	// Silence errors because we will print the error ourselves in main.
	SilenceErrors: true,
	// Don't show usage for every error.
	SilenceUsage: true,
	// RunE because we want errors to affect the return status.
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) < 2 {
			return errors.New("Please include at least an ecosystem and package")
		}
		gcsClient, err := gcs.NewClient(cmd.Context(), option.WithoutAuthentication())
		if err != nil {
			return errors.Wrap(err, "initializing GCS client")
		}
		query := &gcs.Query{
			Prefix: path.Join(args...),
		}
		query.SetAttrSelection([]string{"Name"})
		it := gcsClient.Bucket(*bucket).Objects(cmd.Context(), query)
		for obj, err := range iterx.ToSeq2(it, iterator.Done) {
			if err != nil {
				return errors.Wrap(err, "listing objects")
			}
			io.WriteString(cmd.OutOrStdout(), obj.Name+"\n")
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(getCmd)

	getCmd.Flags().AddGoFlag(flag.Lookup("output"))
	getCmd.Flags().AddGoFlag(flag.Lookup("bucket"))
	getCmd.Flags().AddGoFlag(flag.Lookup("verify"))
	getCmd.Flags().AddGoFlag(flag.Lookup("verify-with"))
	getCmd.Flags().AddGoFlag(flag.Lookup("verify-online"))

	rootCmd.AddCommand(listCmd)

	listCmd.Flags().AddGoFlag(flag.Lookup("bucket"))
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		color.New(color.FgRed).Printf("Error: %v\n", err)
		os.Exit(1)
	}
}
