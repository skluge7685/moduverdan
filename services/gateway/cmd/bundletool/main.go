// Command bundletool prepares, packs and verifies module bundles.
//
//	bundletool stage  --dir MODULE --out DIR --image frontend=REPO@sha256:... --image backend=REPO@sha256:...
//	bundletool pack   --dir DIR --out FILE.tar.gz
//	bundletool verify --bundle FILE.tar.gz [--kubernetes-version V] [--trust-anchor FILE] [--cosign-identity-regexp RE --cosign-issuer URL] ...
//
// verify runs the same checks the gateway runs before it lets an administrator
// approve a module, so a publisher or operator can test a bundle offline.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
	"github.com/moduverdan/moduverdan/internal/platform"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "bundletool:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: bundletool stage|pack|verify [flags]")
	}
	switch args[0] {
	case "stage":
		return stage(args[1:])
	case "pack":
		return pack(args[1:])
	case "verify":
		return verify(args[1:])
	default:
		return fmt.Errorf("unknown command %q (want stage, pack or verify)", args[0])
	}
}

var imageSpec = regexp.MustCompile(`^(frontend|backend)=([a-z0-9][a-z0-9./_:-]*)@(sha256:[a-f0-9]{64})$`)

// stage copies a module directory and pins its images, ready to be signed.
func stage(args []string) error {
	flags := flag.NewFlagSet("stage", flag.ContinueOnError)
	directory := flags.String("dir", "", "module directory (manifest.json and the migrations it lists)")
	out := flags.String("out", "", "directory to write the staged module to")
	var images listFlag
	flags.Var(&images, "image", "role=repository@sha256:digest (repeat for frontend and backend)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *directory == "" || *out == "" {
		return fmt.Errorf("--dir and --out are required")
	}
	raw, err := os.ReadFile(filepath.Join(*directory, modulebundle.ManifestFile)) //nolint:gosec // operator-supplied path
	if err != nil {
		return err
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return fmt.Errorf("decode manifest: %w", err)
	}
	pinned, _ := manifest["images"].(map[string]any)
	if pinned == nil {
		return fmt.Errorf("manifest has no images section")
	}
	for _, spec := range images {
		match := imageSpec.FindStringSubmatch(spec)
		if match == nil {
			return fmt.Errorf("--image %q must look like backend=ghcr.io/org/name@sha256:<64 hex>", spec)
		}
		pinned[match[1]] = map[string]any{"ref": match[2], "digest": match[3]}
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}

	// Pack the original directory to learn which migration files belong to it, then unpack
	// them next to the rewritten manifest. Signatures are never carried over.
	archive, err := modulebundle.PackDirectory(*directory)
	if err != nil {
		return err
	}
	bundle, err := modulebundle.ReadBundle(strings.NewReader(string(archive)))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil { //nolint:gosec // build output directory
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, modulebundle.ManifestFile), append(encoded, '\n'), 0o644); err != nil { //nolint:gosec // public manifest
		return err
	}
	for name, content := range bundle.Files {
		path := filepath.Join(*out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // build output directory
			return err
		}
		if err := os.WriteFile(path, content, 0o644); err != nil { //nolint:gosec // public migration
			return err
		}
	}
	fmt.Printf("staged %s with %d pinned image(s) in %s\n", modulebundle.ManifestFile, len(images), *out)
	return nil
}

func pack(args []string) error {
	flags := flag.NewFlagSet("pack", flag.ContinueOnError)
	directory := flags.String("dir", "", "module directory")
	out := flags.String("out", "", "bundle file to write")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *directory == "" || *out == "" {
		return fmt.Errorf("--dir and --out are required")
	}
	archive, err := modulebundle.PackDirectory(*directory)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, archive, 0o644); err != nil { //nolint:gosec // bundles are public artifacts
		return err
	}
	fmt.Printf("wrote %s (%d bytes)\n", *out, len(archive))
	return nil
}

func verify(args []string) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	bundlePath := flags.String("bundle", "", "bundle file")
	schema := flags.String("schema", "docs/module-contract/manifest.schema.json", "module contract schema")
	anchors := flags.String("trust-anchor", "", "file with trusted Ed25519 public keys, one per line")
	platformVersion := flags.String("platform-version", "", "platform version to check compatibility against (required)")
	kubernetesVersion := flags.String("kubernetes-version", "", "Kubernetes version the module's constraint is enforced against (optional)")
	cosignBinary := flags.String("cosign", "cosign", "cosign binary")
	identity := flags.String("cosign-identity-regexp", "", "accepted Sigstore certificate identity (regular expression)")
	issuer := flags.String("cosign-issuer", "", "accepted Sigstore OIDC issuer")
	verifyImages := flags.Bool("verify-images", false, "also verify the image signatures (needs registry access)")
	allowPlaceholders := flags.Bool("allow-placeholder-digests", false, "accept placeholder digests (development only)")
	var prefixes listFlag
	flags.Var(&prefixes, "allowed-image-prefix", "allowed image registry/namespace prefix (repeat)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *bundlePath == "" || *platformVersion == "" {
		return fmt.Errorf("--bundle and --platform-version are required")
	}
	file, err := os.Open(*bundlePath) //nolint:gosec // operator-supplied path
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	bundle, err := modulebundle.ReadBundle(file)
	if err != nil {
		return err
	}
	validator, err := platform.NewManifestValidator(*schema)
	if err != nil {
		return err
	}
	trusted, err := platform.LoadTrustAnchors(*anchors)
	if err != nil {
		return err
	}
	policy := modulebundle.Policy{
		Schema: validator, TrustAnchors: trusted, PlatformVersion: *platformVersion, KubernetesVersion: *kubernetesVersion,
		AllowedImagePrefixes: prefixes, AllowPlaceholderDigests: *allowPlaceholders,
		MaxCPUMillis: 4000, MaxMemoryBytes: 8 << 30,
	}
	if *identity != "" || *issuer != "" {
		cosign := modulebundle.Cosign{Binary: *cosignBinary, IdentityRegexp: *identity, Issuer: *issuer}
		policy.BlobVerifier = cosign
		if *verifyImages {
			policy.ImageVerifier = cosign
		}
	}

	report := modulebundle.Verify(context.Background(), bundle, policy)
	for _, check := range report.Checks {
		fmt.Printf("%-5s %-17s %s\n", check.Status, check.ID, check.Detail)
	}
	if !report.OK {
		return fmt.Errorf("%s %s did not pass verification", report.ModuleID, report.Version)
	}
	fmt.Printf("%s %s passed verification (bundle %s)\n", report.ModuleID, report.Version, report.BundleDigest)
	return nil
}
