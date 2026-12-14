package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/moduverdan/moduverdan/internal/modulebundle"
)

const (
	candidateLifetime = time.Hour
	// Room for the multipart envelope around a maximum-size bundle.
	maxPreviewRequestBytes = modulebundle.MaxBundleBytes + 1<<20
	referenceModuleID      = "reference"
	statusInstalled        = "installed"
	statusApproved         = "approved"
)

var unsafeFilenameCharacters = regexp.MustCompile(`[^A-Za-z0-9._-]`)

type previewRequest struct {
	Source     string `json:"source"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
}

// requestError is a problem with what the client sent; the message is safe to show.
type requestError struct {
	status  int
	message string
}

func (e requestError) Error() string { return e.message }

func badRequest(format string, args ...any) error {
	return requestError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

// obtainBundle reads the bundle from one of the three sources: an upload, a
// GitHub release or the reference module shipped with the platform.
func (s *APIServer) obtainBundle(ctx context.Context, w http.ResponseWriter, r *http.Request) (*modulebundle.Bundle, string, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, "", badRequest("send a JSON source description or a multipart bundle upload")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPreviewRequestBytes)

	switch mediaType {
	case "multipart/form-data":
		return s.readUpload(r, params["boundary"])
	case "application/json":
		var request previewRequest
		decoder := json.NewDecoder(io.LimitReader(r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			return nil, "", badRequest("the source description is not valid")
		}
		switch request.Source {
		case "reference":
			archive, err := modulebundle.PackDirectory(s.config.ReferenceBundleDir)
			if err != nil {
				s.logger.Error("pack the reference module", "error", err)
				return nil, "", requestError{http.StatusInternalServerError, "the reference module bundle is unavailable"}
			}
			bundle, err := modulebundle.ReadBundle(strings.NewReader(string(archive)))
			return bundle, "reference", err
		case "github":
			if s.config.GitHub == nil {
				return nil, "", badRequest("installing from GitHub releases is not enabled; the operator must set MODULE_GITHUB_REPOSITORIES")
			}
			bundle, err := s.config.GitHub.Fetch(ctx, request.Repository, request.Tag)
			if errors.Is(err, ErrSourceNotAllowed) {
				return nil, "", requestError{http.StatusForbidden, err.Error()}
			}
			return bundle, "github:" + request.Repository + "@" + request.Tag, err
		default:
			return nil, "", badRequest("source must be reference, github or an uploaded bundle")
		}
	default:
		return nil, "", requestError{http.StatusUnsupportedMediaType, "send application/json or multipart/form-data"}
	}
}

func (s *APIServer) readUpload(r *http.Request, boundary string) (*modulebundle.Bundle, string, error) {
	if boundary == "" {
		return nil, "", badRequest("the multipart upload has no boundary")
	}
	reader := multipart.NewReader(r.Body, boundary)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, "", badRequest("the upload has no \"bundle\" file")
		}
		if err != nil {
			return nil, "", badRequest("the upload is damaged or too large")
		}
		if part.FormName() != "bundle" {
			continue
		}
		name := unsafeFilenameCharacters.ReplaceAllString(part.FileName(), "_")
		if len(name) > 80 {
			name = name[:80]
		}
		bundle, err := modulebundle.ReadBundle(part)
		return bundle, "upload:" + name, err
	}
}

// previewModule verifies a bundle and, if every check passes, keeps exactly
// the verified bytes as a candidate that can be approved.
func (s *APIServer) previewModule(w http.ResponseWriter, r *http.Request) {
	if !validSameOrigin(r.Header.Get("Origin"), s.config.PublicOrigin) {
		http.Error(w, "request origin is not allowed", http.StatusForbidden)
		return
	}
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	bundle, source, err := s.obtainBundle(r.Context(), w, r)
	if err != nil {
		var problem requestError
		if errors.As(err, &problem) {
			http.Error(w, problem.message, problem.status)
			return
		}
		// A bundle that cannot even be read is a verification failure, shown as such.
		setAuditDetail(r.Context(), "rejected", err.Error())
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	report := modulebundle.Verify(r.Context(), bundle, s.config.Policy)
	setAuditDetail(r.Context(), "source", source)
	setAuditDetail(r.Context(), "module", report.ModuleID)
	setAuditDetail(r.Context(), "version", report.Version)
	setAuditDetail(r.Context(), "bundleDigest", report.BundleDigest)
	setAuditDetail(r.Context(), "verified", report.OK)
	setAuditDetail(r.Context(), "failedChecks", checkIDs(report, modulebundle.Fail))

	response := map[string]any{"report": report}
	if report.OK {
		id, err := randomID()
		if err != nil {
			s.logger.Error("create candidate id", "error", err)
			http.Error(w, "module service unavailable", http.StatusInternalServerError)
			return
		}
		encoded, err := json.Marshal(report)
		if err != nil {
			s.logger.Error("encode verification report", "error", err)
			http.Error(w, "module service unavailable", http.StatusInternalServerError)
			return
		}
		candidate := ModuleCandidate{
			ID: id, CreatedBy: user.Subject, Source: source, ModuleID: report.ModuleID, Version: report.Version,
			BundleDigest: report.BundleDigest, Bundle: bundle.Raw, Report: encoded, ExpiresAt: time.Now().Add(candidateLifetime),
		}
		if err := s.store.SaveCandidate(r.Context(), candidate); err != nil {
			s.logger.Error("save module candidate", "error", err)
			http.Error(w, "module service unavailable", http.StatusServiceUnavailable)
			return
		}
		response["candidateId"] = id
	}
	writeJSON(w, http.StatusOK, response)
}

func checkIDs(report modulebundle.Report, status modulebundle.Status) []string {
	ids := []string{}
	for _, check := range report.Checks {
		if check.Status == status {
			ids = append(ids, check.ID)
		}
	}
	return ids
}

// installModule approves a candidate. The bundle is verified again against the
// current policy, so nothing that passed earlier but no longer holds is installed.
func (s *APIServer) installModule(w http.ResponseWriter, r *http.Request) {
	if !validSameOrigin(r.Header.Get("Origin"), s.config.PublicOrigin) {
		http.Error(w, "request origin is not allowed", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var request struct {
		CandidateID         string   `json:"candidateId"`
		ApprovedPermissions []string `json:"approvedPermissions"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request.CandidateID == "" {
		http.Error(w, "invalid permission approval", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid permission approval", http.StatusBadRequest)
		return
	}

	candidate, err := s.store.Candidate(r.Context(), request.CandidateID)
	if errors.Is(err, ErrCandidateNotFound) {
		http.Error(w, "the verified bundle expired or does not exist; check the module again", http.StatusNotFound)
		return
	}
	if err != nil {
		s.logger.Error("read module candidate", "error", err)
		http.Error(w, "module service unavailable", http.StatusServiceUnavailable)
		return
	}
	setAuditDetail(r.Context(), "module", candidate.ModuleID)
	setAuditDetail(r.Context(), "version", candidate.Version)
	setAuditDetail(r.Context(), "bundleDigest", candidate.BundleDigest)
	setAuditDetail(r.Context(), "source", candidate.Source)

	bundle, err := modulebundle.ReadBundle(strings.NewReader(string(candidate.Bundle)))
	if err != nil {
		s.logger.Error("read stored module candidate", "error", err)
		http.Error(w, "the stored bundle is damaged; check the module again", http.StatusUnprocessableEntity)
		return
	}
	report := modulebundle.Verify(r.Context(), bundle, s.config.Policy)
	if !report.OK {
		setAuditDetail(r.Context(), "failedChecks", checkIDs(report, modulebundle.Fail))
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the bundle no longer passes verification", "report": report})
		return
	}
	granted, err := validateApprovals(report.Permissions, request.ApprovedPermissions)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	params := InstallParams{
		Manifest: bundle.Manifest, ModuleID: report.ModuleID, Version: report.Version,
		Status: statusApproved, Source: candidate.Source, BundleDigest: candidate.BundleDigest, Granted: granted,
	}
	// The platform runs the reference module itself; any other module waits for deployment.
	if report.ModuleID == referenceModuleID {
		params.Status, params.FrontendURL = statusInstalled, s.config.ModuleFrontendURL
	}
	setAuditDetail(r.Context(), "grantedPermissions", granted)
	setAuditDetail(r.Context(), "warnings", checkIDs(report, modulebundle.Warn))
	if err := s.store.InstallModule(r.Context(), params); err != nil {
		if errors.Is(err, ErrModuleAlreadyInstalled) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		s.logger.Error("install module", "error", err)
		http.Error(w, "module installation failed", http.StatusInternalServerError)
		return
	}
	if err := s.store.DeleteCandidate(r.Context(), candidate.ID); err != nil {
		s.logger.Error("delete installed module candidate", "error", err)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": report.ModuleID, "version": report.Version, "status": params.Status})
}
