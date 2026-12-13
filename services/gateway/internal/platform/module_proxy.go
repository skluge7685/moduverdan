package platform

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"
)

type moduleSubjectContextKey struct{}
type moduleBodyHashContextKey struct{}

const moduleMaxRequestBody = 4096

func NewReferenceProxy(target *url.URL, sharedSecret string, logger *slog.Logger) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			request := pr.Out
			request.URL.Path = "/api/messages"
			request.URL.RawPath = ""
			request.URL.RawQuery = ""
			// The module receives a signed identity, never the user's own credentials.
			for _, header := range []string{
				"Cookie", "Authorization",
				"X-Moduverdan-Subject", "X-Moduverdan-Timestamp", "X-Moduverdan-Signature", "X-Moduverdan-Body-SHA256",
			} {
				request.Header.Del(header)
			}
			subject, _ := pr.In.Context().Value(moduleSubjectContextKey{}).(string)
			bodyHash, _ := pr.In.Context().Value(moduleBodyHashContextKey{}).(string)
			timestamp := strconv.FormatInt(time.Now().Unix(), 10)
			request.Header.Set("X-Moduverdan-Subject", subject)
			request.Header.Set("X-Moduverdan-Timestamp", timestamp)
			request.Header.Set("X-Moduverdan-Body-SHA256", bodyHash)
			request.Header.Set("X-Moduverdan-Signature", signModuleRequest(request.Method, request.URL.Path, timestamp, subject, bodyHash, sharedSecret))
		},
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		logger.Error("proxy request to reference backend", "error", err)
		http.Error(w, "reference module unavailable", http.StatusBadGateway)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		user, ok := UserFromContext(request.Context())
		if !ok || user.Subject == "" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if request.Body == nil {
			request.Body = http.NoBody
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, request.Body, moduleMaxRequestBody))
		if err != nil {
			http.Error(w, "module request body is too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		if request.Body != nil {
			_ = request.Body.Close()
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
		request.ContentLength = int64(len(body))
		bodyDigest := sha256.Sum256(body)
		ctx := context.WithValue(request.Context(), moduleSubjectContextKey{}, user.Subject)
		ctx = context.WithValue(ctx, moduleBodyHashContextKey{}, hex.EncodeToString(bodyDigest[:]))
		proxy.ServeHTTP(w, request.WithContext(ctx))
	})
}

func signModuleRequest(method, path, timestamp, subject, bodyHash, sharedSecret string) string {
	payload := method + "\n" + path + "\n" + timestamp + "\n" + subject + "\n" + bodyHash
	mac := hmac.New(sha256.New, []byte(sharedSecret))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}
