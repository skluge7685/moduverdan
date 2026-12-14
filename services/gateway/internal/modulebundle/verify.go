package modulebundle

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Status of a single check. A bundle may only be approved when no check failed;
// warnings are shown to the administrator and recorded.
type Status string

const (
	Pass Status = "pass"
	Warn Status = "warn"
	Fail Status = "fail"
)

type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

type EventInfo struct {
	Subject   string `json:"subject"`
	Direction string `json:"direction"`
}

type ImageInfo struct {
	Role       string `json:"role"`
	Repository string `json:"repository"`
	Digest     string `json:"digest"`
}

// Report is what the administrator sees before approving a module.
type Report struct {
	ModuleID     string      `json:"id"`
	Name         string      `json:"name"`
	Version      string      `json:"version"`
	BundleDigest string      `json:"bundleDigest"`
	Permissions  []string    `json:"permissions"`
	Events       []EventInfo `json:"events"`
	Images       []ImageInfo `json:"images"`
	Checks       []Check     `json:"checks"`
	// OK is true only if no check failed.
	OK bool `json:"ok"`
}

// SchemaValidator validates a manifest against the module contract schema.
type SchemaValidator interface {
	Validate([]byte) error
}

// Policy is everything the platform decides, as opposed to the bundle.
type Policy struct {
	Schema          SchemaValidator
	TrustAnchors    []ed25519.PublicKey
	BlobVerifier    BlobVerifier  // nil: Sigstore manifest signatures are not accepted
	ImageVerifier   ImageVerifier // nil: image signatures are NOT verified (insecure development mode)
	PlatformVersion string
	// KubernetesVersion is empty while no cluster is connected.
	KubernetesVersion string
	// AllowedImagePrefixes lists the registries/namespaces images may come from.
	AllowedImagePrefixes []string
	// AllowPlaceholderDigests accepts all-zero digests; only for local development.
	AllowPlaceholderDigests bool
	MaxCPUMillis            int64
	MaxMemoryBytes          int64
}

type manifest struct {
	APIVersion string `json:"apiVersion"`
	Metadata   struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"metadata"`
	Compatibility struct {
		Platform   string `json:"platform"`
		Kubernetes string `json:"kubernetes"`
	} `json:"compatibility"`
	Images struct {
		Frontend image `json:"frontend"`
		Backend  image `json:"backend"`
	} `json:"images"`
	Routes []struct {
		Path   string `json:"path"`
		Target string `json:"target"`
	} `json:"routes"`
	Menus       []menu   `json:"menus"`
	Permissions []string `json:"permissions"`
	Migrations  []struct {
		Version  int    `json:"version"`
		Path     string `json:"path"`
		Checksum string `json:"checksum"`
	} `json:"migrations"`
	Events []struct {
		Subject    string `json:"subject"`
		Direction  string `json:"direction"`
		Idempotent bool   `json:"idempotent"`
	} `json:"events"`
	Resources struct {
		Requests quantity `json:"requests"`
		Limits   quantity `json:"limits"`
	} `json:"resources"`
}

type image struct {
	Ref    string `json:"ref"`
	Digest string `json:"digest"`
}

type quantity struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

type menu struct {
	Path       string `json:"path"`
	Permission string `json:"permission"`
	Children   []menu `json:"children"`
}

var (
	reservedIDs     = map[string]bool{"api": true, "auth": true, "admin": true, "platform": true, "healthz": true, "readyz": true, "static": true, "assets": true, "system": true}
	placeholderZero = "sha256:" + strings.Repeat("0", 64)
)

type reportBuilder struct{ checks []Check }

func (r *reportBuilder) add(id, title string, status Status, detail string) {
	r.checks = append(r.checks, Check{ID: id, Title: title, Status: status, Detail: detail})
}

func (r *reportBuilder) result(id, title string, problems, warnings []string, passDetail string) {
	switch {
	case len(problems) > 0:
		r.add(id, title, Fail, strings.Join(problems, "; "))
	case len(warnings) > 0:
		r.add(id, title, Warn, strings.Join(warnings, "; "))
	default:
		r.add(id, title, Pass, passDetail)
	}
}

// Verify runs every check and returns the report. It never stops at the first
// problem, so an administrator sees everything that is wrong at once.
func Verify(ctx context.Context, bundle *Bundle, policy Policy) Report {
	report := Report{BundleDigest: bundle.Digest}
	builder := &reportBuilder{}

	var m manifest
	schemaErr := policy.Schema.Validate(bundle.Manifest)
	if schemaErr != nil {
		builder.add("schema", "Manifest follows the module contract", Fail, schemaErr.Error())
	} else if err := json.Unmarshal(bundle.Manifest, &m); err != nil {
		builder.add("schema", "Manifest follows the module contract", Fail, "manifest cannot be decoded: "+err.Error())
		schemaErr = err
	} else {
		builder.add("schema", "Manifest follows the module contract", Pass, "valid for "+m.APIVersion)
	}
	if schemaErr == nil {
		report.ModuleID, report.Name, report.Version = m.Metadata.ID, m.Metadata.Name, m.Metadata.Version
		report.Permissions = append([]string(nil), m.Permissions...)
		for _, e := range m.Events {
			report.Events = append(report.Events, EventInfo{Subject: e.Subject, Direction: e.Direction})
		}
		report.Images = []ImageInfo{
			{Role: "frontend", Repository: m.Images.Frontend.Ref, Digest: m.Images.Frontend.Digest},
			{Role: "backend", Repository: m.Images.Backend.Ref, Digest: m.Images.Backend.Digest},
		}
	}

	checkSignature(ctx, builder, bundle, policy)
	if schemaErr == nil {
		checkIdentity(builder, m)
		checkMigrations(builder, bundle, m)
		checkImages(builder, m, policy)
		checkImageSignatures(ctx, builder, m, policy)
		checkCompatibility(builder, m, policy)
		checkNamespaces(builder, m)
		checkEvents(builder, m)
		checkResources(builder, m, policy)
	}

	report.Checks = builder.checks
	report.OK = true
	for _, check := range report.Checks {
		if check.Status == Fail {
			report.OK = false
		}
	}
	return report
}

func checkSignature(ctx context.Context, b *reportBuilder, bundle *Bundle, policy Policy) {
	const id, title = "signature", "Manifest is signed by a trusted publisher"
	if len(bundle.Ed25519Signature) == 0 && len(bundle.SigstoreBundle) == 0 {
		b.add(id, title, Fail, "the bundle is unsigned: it contains neither "+SignatureFile+" nor "+SigstoreBundleFile)
		return
	}
	var problems []string
	if len(bundle.Ed25519Signature) > 0 {
		err := verifyEd25519(policy.TrustAnchors, bundle.Manifest, bundle.Ed25519Signature)
		if err == nil {
			b.add(id, title, Pass, "valid Ed25519 signature from a trusted key")
			return
		}
		problems = append(problems, "Ed25519: "+err.Error())
	}
	if len(bundle.SigstoreBundle) > 0 {
		if policy.BlobVerifier == nil {
			problems = append(problems, "Sigstore: no Sigstore identity is trusted by this platform")
		} else if err := policy.BlobVerifier.VerifyBlob(ctx, bundle.Manifest, bundle.SigstoreBundle); err != nil {
			problems = append(problems, "Sigstore: "+err.Error())
		} else {
			b.add(id, title, Pass, "valid Sigstore signature from the trusted identity")
			return
		}
	}
	b.add(id, title, Fail, strings.Join(problems, "; "))
}

func verifyEd25519(anchors []ed25519.PublicKey, manifest, encoded []byte) error {
	if len(anchors) == 0 {
		return fmt.Errorf("no trust anchor is configured")
	}
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil || len(signature) != ed25519.SignatureSize {
		return fmt.Errorf("the signature is malformed")
	}
	for _, key := range anchors {
		if ed25519.Verify(key, manifest, signature) {
			return nil
		}
	}
	return fmt.Errorf("the signature does not match any trusted key")
}

func checkIdentity(b *reportBuilder, m manifest) {
	const id, title = "identity", "Module identity is allowed"
	if reservedIDs[m.Metadata.ID] {
		b.add(id, title, Fail, fmt.Sprintf("%q is reserved for the platform", m.Metadata.ID))
		return
	}
	b.add(id, title, Pass, fmt.Sprintf("%s %s", m.Metadata.ID, m.Metadata.Version))
}

func checkMigrations(b *reportBuilder, bundle *Bundle, m manifest) {
	const id, title = "migrations", "Migrations are complete, unmodified and stay in the module's schema"
	var problems []string
	schema := SchemaName(m.Metadata.ID)
	declared := map[string]bool{}
	for index, migration := range m.Migrations {
		declared[migration.Path] = true
		if migration.Version != index+1 {
			problems = append(problems, fmt.Sprintf("migration versions must run 1,2,3,... but %s has version %d", migration.Path, migration.Version))
		}
		content, ok := bundle.Files[migration.Path]
		if !ok {
			problems = append(problems, migration.Path+" is listed in the manifest but missing from the bundle")
			continue
		}
		sum := sha256.Sum256(content)
		if "sha256:"+hex.EncodeToString(sum[:]) != migration.Checksum {
			problems = append(problems, migration.Path+" does not match its checksum in the manifest")
			continue
		}
		for _, finding := range UnsafeSQL(schema, string(content)) {
			problems = append(problems, fmt.Sprintf("%s: %s", migration.Path, finding))
		}
	}
	for name := range bundle.Files {
		if !declared[name] {
			problems = append(problems, name+" is in the bundle but not declared in the manifest")
		}
	}
	b.result(id, title, sortedUnique(problems), nil, fmt.Sprintf("%d migration(s) verified for schema %q", len(m.Migrations), schema))
}

func checkImages(b *reportBuilder, m manifest, policy Policy) {
	const id, title = "images", "Images are pinned by digest and come from an allowed registry"
	var problems, warnings []string
	for role, img := range map[string]image{"frontend": m.Images.Frontend, "backend": m.Images.Backend} {
		if strings.Contains(img.Ref, "@") || strings.LastIndex(img.Ref, ":") > strings.LastIndex(img.Ref, "/") {
			problems = append(problems, fmt.Sprintf("%s image %q must not contain a tag or digest; the digest field pins it", role, img.Ref))
		}
		if !hasAnyPrefix(img.Ref, policy.AllowedImagePrefixes) {
			problems = append(problems, fmt.Sprintf("%s image %q is not from an allowed registry", role, img.Ref))
		}
		if img.Digest == placeholderZero {
			if policy.AllowPlaceholderDigests {
				warnings = append(warnings, fmt.Sprintf("%s image has a placeholder digest (development only)", role))
			} else {
				problems = append(problems, fmt.Sprintf("%s image has a placeholder digest; publish the image and pin its real digest", role))
			}
		}
	}
	if len(policy.AllowedImagePrefixes) == 0 {
		problems = append(problems, "no image registry is allowed by the platform configuration")
	}
	b.result(id, title, sortedUnique(problems), sortedUnique(warnings), "frontend and backend are pinned and from an allowed registry")
}

func checkImageSignatures(ctx context.Context, b *reportBuilder, m manifest, policy Policy) {
	const id, title = "image-signatures", "Images are signed by a trusted identity"
	if policy.ImageVerifier == nil {
		b.add(id, title, Warn, "image signatures were NOT verified: image verification is switched off (insecure development mode)")
		return
	}
	var problems []string
	for _, entry := range []struct {
		role string
		img  image
	}{{"frontend", m.Images.Frontend}, {"backend", m.Images.Backend}} {
		if entry.img.Digest == placeholderZero {
			problems = append(problems, fmt.Sprintf("%s image has a placeholder digest and cannot have a signature", entry.role))
			continue
		}
		if err := policy.ImageVerifier.VerifyImage(ctx, entry.img.Ref, entry.img.Digest); err != nil {
			problems = append(problems, fmt.Sprintf("%s image: %s", entry.role, err))
		}
	}
	b.result(id, title, problems, nil, "both images carry a valid signature from the trusted identity")
}

func checkCompatibility(b *reportBuilder, m manifest, policy Policy) {
	const id, title = "compatibility", "Module is compatible with this platform"
	var problems, warnings []string
	if ok, err := Satisfies(policy.PlatformVersion, m.Compatibility.Platform); err != nil {
		problems = append(problems, "platform: "+err.Error())
	} else if !ok {
		problems = append(problems, fmt.Sprintf("the module requires platform %s but this is %s", m.Compatibility.Platform, policy.PlatformVersion))
	}
	switch {
	case m.Compatibility.Kubernetes == "":
	case policy.KubernetesVersion == "":
		warnings = append(warnings, fmt.Sprintf("Kubernetes %s is checked when the module is deployed to a cluster", m.Compatibility.Kubernetes))
	default:
		if ok, err := Satisfies(policy.KubernetesVersion, m.Compatibility.Kubernetes); err != nil {
			problems = append(problems, "kubernetes: "+err.Error())
		} else if !ok {
			problems = append(problems, fmt.Sprintf("the module requires Kubernetes %s but the cluster runs %s", m.Compatibility.Kubernetes, policy.KubernetesVersion))
		}
	}
	b.result(id, title, problems, warnings, fmt.Sprintf("platform %s satisfies %s", policy.PlatformVersion, m.Compatibility.Platform))
}

var routeName = regexp.MustCompile(`^/(api/)?([a-z][a-z0-9-]*)(/.*)?$`)

func checkNamespaces(b *reportBuilder, m manifest) {
	const id, title = "namespaces", "Permissions, routes and menus stay in the module's own namespace"
	var problems []string
	owner := m.Metadata.ID
	for _, permission := range m.Permissions {
		if prefix, _, _ := strings.Cut(permission, "."); prefix != owner {
			problems = append(problems, fmt.Sprintf("permission %q is outside the %q namespace", permission, owner))
		}
	}
	inNamespace := func(path string) bool {
		match := routeName.FindStringSubmatch(path)
		return match != nil && match[2] == owner && !strings.Contains(path, "..")
	}
	for _, route := range m.Routes {
		if !inNamespace(route.Path) {
			problems = append(problems, fmt.Sprintf("route %q must be /%s or /api/%s", route.Path, owner, owner))
		}
	}
	var walk func(items []menu)
	walk = func(items []menu) {
		for _, item := range items {
			if !inNamespace(item.Path) {
				problems = append(problems, fmt.Sprintf("menu path %q must be below /%s", item.Path, owner))
			}
			if item.Permission != "" && !contains(m.Permissions, item.Permission) {
				problems = append(problems, fmt.Sprintf("menu permission %q is not declared in permissions", item.Permission))
			}
			walk(item.Children)
		}
	}
	walk(m.Menus)
	b.result(id, title, sortedUnique(problems), nil, fmt.Sprintf("%d permission(s), %d route(s)", len(m.Permissions), len(m.Routes)))
}

func checkEvents(b *reportBuilder, m manifest) {
	const id, title = "events", "Events are versioned, idempotent and published in the module's namespace"
	var problems, warnings []string
	for _, event := range m.Events {
		switch event.Direction {
		case "publish":
			if !strings.HasPrefix(event.Subject, m.Metadata.ID+".") {
				problems = append(problems, fmt.Sprintf("published subject %q must start with %q", event.Subject, m.Metadata.ID+"."))
			}
		case "consume":
			if !event.Idempotent {
				problems = append(problems, fmt.Sprintf("consumer of %q must be idempotent", event.Subject))
			}
			warnings = append(warnings, fmt.Sprintf("consumes %s", event.Subject))
		}
	}
	b.result(id, title, sortedUnique(problems), sortedUnique(warnings), "the module publishes and consumes no events")
}

func checkResources(b *reportBuilder, m manifest, policy Policy) {
	const id, title = "resources", "Resource requests and limits are valid and within platform limits"
	var problems []string
	requestCPU, err1 := parseCPU(m.Resources.Requests.CPU)
	limitCPU, err2 := parseCPU(m.Resources.Limits.CPU)
	requestMemory, err3 := parseMemory(m.Resources.Requests.Memory)
	limitMemory, err4 := parseMemory(m.Resources.Limits.Memory)
	for _, err := range []error{err1, err2, err3, err4} {
		if err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) == 0 {
		if requestCPU > limitCPU {
			problems = append(problems, "cpu request is above its limit")
		}
		if requestMemory > limitMemory {
			problems = append(problems, "memory request is above its limit")
		}
		if policy.MaxCPUMillis > 0 && limitCPU > policy.MaxCPUMillis {
			problems = append(problems, fmt.Sprintf("cpu limit %s exceeds the platform maximum of %dm", m.Resources.Limits.CPU, policy.MaxCPUMillis))
		}
		if policy.MaxMemoryBytes > 0 && limitMemory > policy.MaxMemoryBytes {
			problems = append(problems, fmt.Sprintf("memory limit %s exceeds the platform maximum of %dMi", m.Resources.Limits.Memory, policy.MaxMemoryBytes>>20))
		}
	}
	b.result(id, title, problems, nil, fmt.Sprintf("requests %s/%s, limits %s/%s",
		m.Resources.Requests.CPU, m.Resources.Requests.Memory, m.Resources.Limits.CPU, m.Resources.Limits.Memory))
}

// SchemaName is the PostgreSQL schema (and role) a module owns.
func SchemaName(moduleID string) string { return strings.ReplaceAll(moduleID, "-", "_") }
