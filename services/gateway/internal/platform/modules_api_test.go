package platform

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

var adminUser = User{Subject: "admin-1", Roles: []string{"platform-admin"}}

type previewResult struct {
	CandidateID string              `json:"candidateId"`
	Report      modulebundle.Report `json:"report"`
}

func asAdmin(request *http.Request) *http.Request {
	request.Header.Set("Origin", "https://shell.example")
	return request.WithContext(context.WithValue(request.Context(), userContextKey{}, adminUser))
}

func jsonRequest(path, body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return asAdmin(request)
}

func uploadRequest(t *testing.T, filename string, content []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if filename != "" {
		part, err := writer.CreateFormFile("bundle", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(content)
	}
	field, _ := writer.CreateFormField("note")
	_, _ = field.Write([]byte("ignored"))
	_ = writer.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/admin/modules/preview", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return asAdmin(request)
}

func preview(t *testing.T, server *APIServer, request *http.Request) (int, previewResult, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.previewModule(recorder, request)
	var result previewResult
	_ = json.Unmarshal(recorder.Body.Bytes(), &result)
	return recorder.Code, result, recorder.Body.String()
}

func install(server *APIServer, candidateID string, permissions ...string) *httptest.ResponseRecorder {
	encoded, _ := json.Marshal(map[string]any{"candidateId": candidateID, "approvedPermissions": permissions})
	recorder := httptest.NewRecorder()
	server.installModule(recorder, jsonRequest("/api/admin/modules/install", string(encoded)))
	return recorder
}

func failedCheck(t *testing.T, report modulebundle.Report, id string) modulebundle.Check {
	t.Helper()
	for _, check := range report.Checks {
		if check.ID == id {
			if check.Status != modulebundle.Fail {
				t.Fatalf("check %q = %s, want fail", id, check.Status)
			}
			return check
		}
	}
	t.Fatalf("no %q check in %+v", id, report.Checks)
	return modulebundle.Check{}
}

func TestReferenceModuleIsVerifiedBeforeItCanBeApprovedAndInstalled(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)

	status, result, body := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`))
	if status != http.StatusOK || !result.Report.OK || result.CandidateID == "" {
		t.Fatalf("preview status=%d body=%s", status, body)
	}
	if result.Report.ModuleID != "reference" || len(result.Report.Permissions) != 3 || len(result.Report.Checks) < 9 {
		t.Fatalf("report: %+v", result.Report)
	}
	warnings := map[string]bool{}
	for _, check := range result.Report.Checks {
		if check.Status == modulebundle.Warn {
			warnings[check.ID] = true
		}
	}
	// Development mode: unpublished images and unverified signatures are warnings, never silent.
	for _, id := range []string{"images", "image-signatures", "compatibility", "events"} {
		if !warnings[id] {
			t.Errorf("expected a visible warning for %q: %+v", id, result.Report.Checks)
		}
	}
	if candidate := store.candidates[result.CandidateID]; candidate.Source != "reference" || candidate.CreatedBy != "admin-1" || len(candidate.Bundle) == 0 {
		t.Fatalf("the verified bytes must be kept as a candidate: %+v", candidate)
	}

	recorder := install(server, result.CandidateID, "reference.read", "reference.write")
	if recorder.Code != http.StatusCreated || store.installs != 1 {
		t.Fatalf("install status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	got := store.lastInstall
	if got.ModuleID != "reference" || got.Status != "installed" || got.FrontendURL != "https://module.example/" ||
		got.Source != "reference" || !strings.HasPrefix(got.BundleDigest, "sha256:") || len(got.Granted) != 2 {
		t.Fatalf("install parameters: %+v", got)
	}
	if _, stillThere := store.candidates[result.CandidateID]; stillThere {
		t.Fatal("an installed candidate must be consumed")
	}
	if again := install(server, result.CandidateID, "reference.read"); again.Code != http.StatusNotFound {
		t.Fatalf("a candidate can only be installed once, status = %d", again.Code)
	}
}

func TestInstallRequiresExplicitApprovalOfRequestedPermissions(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)
	_, result, _ := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`))

	for name, permissions := range map[string][]string{
		"nothing approved":        nil,
		"unrequested permission":  {"reference.delete"},
		"foreign permission":      {"platform.admin"},
		"duplicate approval":      {"reference.read", "reference.read"},
		"mixed valid and invalid": {"reference.read", "other.read"},
	} {
		if recorder := install(server, result.CandidateID, permissions...); recorder.Code != http.StatusBadRequest || store.installs != 0 {
			t.Errorf("%s: status=%d installs=%d", name, recorder.Code, store.installs)
		}
	}
	if _, ok := store.candidates[result.CandidateID]; !ok {
		t.Fatal("a refused approval must not consume the candidate")
	}
}

func TestPreviewAndInstallRejectUnsafeOrMalformedRequests(t *testing.T) {
	server := newTestAPIHandlers(t, &memoryPlatformStore{})

	crossOrigin := jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`)
	crossOrigin.Header.Set("Origin", "https://attacker.example")
	if status, _, _ := preview(t, server, crossOrigin); status != http.StatusForbidden {
		t.Errorf("cross-origin preview status = %d", status)
	}
	noOrigin := jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`)
	noOrigin.Header.Del("Origin")
	if status, _, _ := preview(t, server, noOrigin); status != http.StatusForbidden {
		t.Errorf("preview without an origin status = %d", status)
	}
	anonymous := httptest.NewRequest(http.MethodPost, "/api/admin/modules/preview", strings.NewReader(`{"source":"reference"}`))
	anonymous.Header.Set("Origin", "https://shell.example")
	anonymous.Header.Set("Content-Type", "application/json")
	if status, _, _ := preview(t, server, anonymous); status != http.StatusUnauthorized {
		t.Errorf("preview without identity status = %d", status)
	}

	for name, test := range map[string]struct {
		contentType, body string
		want              int
	}{
		"no content type":       {"", `{}`, http.StatusBadRequest},
		"unsupported type":      {"text/plain", `x`, http.StatusUnsupportedMediaType},
		"invalid JSON":          {"application/json", `{`, http.StatusBadRequest},
		"unknown field":         {"application/json", `{"source":"reference","extra":1}`, http.StatusBadRequest},
		"unknown source":        {"application/json", `{"source":"url","url":"http://evil"}`, http.StatusBadRequest},
		"github not enabled":    {"application/json", `{"source":"github","repository":"acme/modules","tag":"v1"}`, http.StatusBadRequest},
		"multipart no boundary": {"multipart/form-data", `x`, http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/admin/modules/preview", strings.NewReader(test.body))
		if test.contentType != "" {
			request.Header.Set("Content-Type", test.contentType)
		}
		if status, _, body := preview(t, server, asAdmin(request)); status != test.want {
			t.Errorf("%s: status = %d, want %d (%s)", name, status, test.want, body)
		}
	}

	for name, body := range map[string]string{
		"invalid JSON":     `{`,
		"no candidate":     `{"approvedPermissions":["reference.read"]}`,
		"unknown field":    `{"candidateId":"x","approvedPermissions":["reference.read"],"extra":true}`,
		"trailing content": `{"candidateId":"x","approvedPermissions":["reference.read"]} {}`,
	} {
		recorder := httptest.NewRecorder()
		server.installModule(recorder, jsonRequest("/api/admin/modules/install", body))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("install %s: status = %d", name, recorder.Code)
		}
	}
	recorder := httptest.NewRecorder()
	crossInstall := jsonRequest("/api/admin/modules/install", `{"candidateId":"x","approvedPermissions":["a.b"]}`)
	crossInstall.Header.Set("Origin", "https://attacker.example")
	server.installModule(recorder, crossInstall)
	if recorder.Code != http.StatusForbidden {
		t.Errorf("cross-origin install status = %d", recorder.Code)
	}
}

func TestUploadedBundlesAreVerifiedAndOtherModulesAreApprovedNotRun(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)
	archive, err := modulebundle.PackDirectory(makeModuleDirectory(t, "notes"))
	if err != nil {
		t.Fatal(err)
	}

	status, result, body := preview(t, server, uploadRequest(t, "../../notes bundle;.tar.gz", archive))
	if status != http.StatusOK || !result.Report.OK || result.CandidateID == "" {
		t.Fatalf("a signed bundle must pass: status=%d %s", status, body)
	}
	if source := store.candidates[result.CandidateID].Source; source != "upload:notes_bundle_.tar.gz" {
		t.Fatalf("the file name must be sanitised in the recorded source: %q", source)
	}
	if recorder := install(server, result.CandidateID, "notes.read"); recorder.Code != http.StatusCreated {
		t.Fatalf("install status=%d %s", recorder.Code, recorder.Body.String())
	}
	if got := store.lastInstall; got.Status != "approved" || got.FrontendURL != "" || got.ModuleID != "notes" {
		t.Fatalf("a module the platform does not run itself must be approved, not installed: %+v", got)
	}
}

func TestTamperedOrUnsignedBundlesAreRejectedWithAnExplicitReport(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)

	tampered := makeModuleDirectory(t, "notes")
	manifestPath := filepath.Join(tampered, "manifest.json")
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(manifest), `"description": "test module"`, `"description": "changed after signing"`, 1)
	if changed == string(manifest) {
		t.Fatal("test setup: the manifest did not change")
	}
	if err := os.WriteFile(manifestPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	archive, err := modulebundle.PackDirectory(tampered)
	if err != nil {
		t.Fatal(err)
	}
	status, result, _ := preview(t, server, uploadRequest(t, "tampered.tgz", archive))
	if status != http.StatusOK || result.Report.OK || result.CandidateID != "" {
		t.Fatalf("a tampered bundle must be reported as failed without a candidate: status=%d %+v", status, result)
	}
	if detail := failedCheck(t, result.Report, "signature").Detail; !strings.Contains(detail, "does not match") {
		t.Fatalf("the report must say why: %q", detail)
	}

	unsigned := makeModuleDirectory(t, "notes")
	if err := os.Remove(filepath.Join(unsigned, "manifest.sig")); err != nil {
		t.Fatal(err)
	}
	archive, _ = modulebundle.PackDirectory(unsigned)
	_, result, _ = preview(t, server, uploadRequest(t, "unsigned.tgz", archive))
	if result.Report.OK || !strings.Contains(failedCheck(t, result.Report, "signature").Detail, "unsigned") {
		t.Fatalf("an unsigned bundle must never be accepted silently: %+v", result.Report.Checks)
	}
	if len(store.candidates) != 0 {
		t.Fatal("failed bundles must not become candidates")
	}
}

func TestHostileOrBrokenUploadsAreRefusedBeforeVerification(t *testing.T) {
	server := newTestAPIHandlers(t, &memoryPlatformStore{})
	for name, test := range map[string]struct {
		request *http.Request
		want    int
	}{
		"not an archive":  {uploadRequest(t, "x.tgz", []byte("plain text")), http.StatusUnprocessableEntity},
		"empty upload":    {uploadRequest(t, "x.tgz", nil), http.StatusUnprocessableEntity},
		"no bundle field": {uploadRequest(t, "", nil), http.StatusBadRequest},
	} {
		if status, _, body := preview(t, server, test.request); status != test.want {
			t.Errorf("%s: status = %d, want %d (%s)", name, status, test.want, body)
		}
	}
}

func TestInstallChecksTheBundleAgainstTheCurrentPolicy(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)
	_, result, _ := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`))

	// The operator revoked trust between the check and the approval.
	server.config.Policy.TrustAnchors = []ed25519.PublicKey{make(ed25519.PublicKey, ed25519.PublicKeySize)}
	recorder := install(server, result.CandidateID, "reference.read")
	if recorder.Code != http.StatusUnprocessableEntity || store.installs != 0 {
		t.Fatalf("status=%d installs=%d", recorder.Code, store.installs)
	}
	var response struct {
		Error  string              `json:"error"`
		Report modulebundle.Report `json:"report"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || response.Report.OK || !strings.Contains(response.Error, "no longer passes") {
		t.Fatalf("the refusal must carry the fresh report: %s", recorder.Body.String())
	}
}

func TestStoreAndCandidateProblemsAreReportedExplicitly(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)

	store.saveErr = errors.New("database down")
	if status, _, _ := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`)); status != http.StatusServiceUnavailable {
		t.Errorf("a failing candidate store status = %d", status)
	}
	store.saveErr = nil
	_, result, _ := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`))

	if recorder := install(server, "does-not-exist", "reference.read"); recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "check the module again") {
		t.Errorf("unknown candidate: %d %s", recorder.Code, recorder.Body.String())
	}
	store.candidateErr = errors.New("database down")
	if recorder := install(server, result.CandidateID, "reference.read"); recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("candidate read failure status = %d", recorder.Code)
	}
	store.candidateErr = nil

	store.candidates["damaged"] = ModuleCandidate{ID: "damaged", Bundle: []byte("not an archive")}
	if recorder := install(server, "damaged", "reference.read"); recorder.Code != http.StatusUnprocessableEntity {
		t.Errorf("damaged stored bundle status = %d", recorder.Code)
	}

	store.installErr = ErrModuleAlreadyInstalled
	if recorder := install(server, result.CandidateID, "reference.read"); recorder.Code != http.StatusConflict {
		t.Errorf("already installed status = %d", recorder.Code)
	}
	store.installErr = errors.New("database down")
	if recorder := install(server, result.CandidateID, "reference.read"); recorder.Code != http.StatusInternalServerError {
		t.Errorf("install failure status = %d", recorder.Code)
	}
	store.installErr = nil
	store.deleteErr = errors.New("cleanup failed")
	if recorder := install(server, result.CandidateID, "reference.read"); recorder.Code != http.StatusCreated {
		t.Errorf("a failed candidate cleanup must not undo the installation, status = %d", recorder.Code)
	}
}

func TestReferenceBundleProblemsAreReportedWithoutLeakingPaths(t *testing.T) {
	server := newTestAPIHandlers(t, &memoryPlatformStore{})
	server.config.ReferenceBundleDir = filepath.Join(t.TempDir(), "missing")
	status, _, body := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"reference"}`))
	if status != http.StatusInternalServerError || strings.Contains(body, "missing") {
		t.Fatalf("status=%d body=%q", status, body)
	}
}

func TestGitHubReleasesAreVerifiedLikeAnyOtherBundle(t *testing.T) {
	store := &memoryPlatformStore{}
	server := newTestAPIHandlers(t, store)
	archive, err := modulebundle.PackDirectory(makeModuleDirectory(t, "notes"))
	if err != nil {
		t.Fatal(err)
	}
	fake := newGitHubFake(t, archive)
	server.config.GitHub = fake.source("")

	status, result, body := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"github","repository":"acme/modules","tag":"v1.0.0"}`))
	if status != http.StatusOK || !result.Report.OK {
		t.Fatalf("status=%d %s", status, body)
	}
	if source := store.candidates[result.CandidateID].Source; source != "github:acme/modules@v1.0.0" {
		t.Fatalf("source = %q", source)
	}
	if status, _, _ := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"github","repository":"evil/modules","tag":"v1.0.0"}`)); status != http.StatusForbidden {
		t.Errorf("a repository the operator did not allow must be forbidden, status = %d", status)
	}
	fake.releaseStatus = http.StatusNotFound
	if status, _, body := preview(t, server, jsonRequest("/api/admin/modules/preview", `{"source":"github","repository":"acme/modules","tag":"v9"}`)); status != http.StatusUnprocessableEntity || !strings.Contains(body, "was not found") {
		t.Errorf("a missing release must be explained: %d %s", status, body)
	}
}
