package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testToken = "0123456789abcdef0123456789abcdef"

func TestCheckHTTPAuth(t *testing.T) {
	if err := checkHTTPAuth("", ""); err != nil {
		t.Errorf("stdio mode without token = %v, want nil", err)
	}
	if err := checkHTTPAuth("", "short"); err != nil {
		t.Errorf("stdio mode ignores the token: %v", err)
	}
	for name, token := range map[string]string{
		"missing":    "",
		"short":      "secret",
		"whitespace": testToken + " x",
	} {
		t.Run(name, func(t *testing.T) {
			if err := checkHTTPAuth(":8765", token); err == nil {
				t.Fatalf("HTTP token %q was accepted", token)
			}
		})
	}
	if err := checkHTTPAuth(":8765", testToken); err != nil {
		t.Errorf("strong token = %v, want nil", err)
	}
}

func TestRequireToken(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler := requireToken(testToken, next)
	for _, tc := range []struct {
		name   string
		header string
		want   int
	}{
		{"missing", "", http.StatusUnauthorized},
		{"wrong", "Bearer other", http.StatusUnauthorized},
		{"positive", "Bearer " + testToken, http.StatusNoContent},
		{"lowercase scheme", "bearer " + testToken, http.StatusNoContent},
		{"extra space", "Bearer  " + testToken, http.StatusUnauthorized},
		{"trailing space", "Bearer " + testToken + " ", http.StatusUnauthorized},
		{"basic scheme", "Basic " + testToken, http.StatusUnauthorized},
		{"token only", testToken, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusUnauthorized {
				if got := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
					t.Errorf("WWW-Authenticate = %q", got)
				}
			}
		})
	}
}

func TestLimitBody(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler := limitBody(next)

	tooLarge := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("x"))
	tooLarge.ContentLength = maxRequestBody + 1
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, tooLarge)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", rec.Code)
	}

	allowed := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
	allowed.ContentLength = maxRequestBody
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, allowed)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("allowed body status = %d, want 204", rec.Code)
	}
}

func TestMuxExposesOnlyHealthzWithoutToken(t *testing.T) {
	mux := newMux(testToken, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for path, want := range map[string]int{"/healthz": 200, "/mcp": 401, "/other": 404} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
	}
}

func TestLimitBodyChunked(t *testing.T) {
	var readErr error
	handler := limitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.Copy(io.Discard, r.Body)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", io.LimitReader(zeroReader{}, maxRequestBody+10))
	req.ContentLength = -1
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if readErr == nil {
		t.Fatal("chunked body over the limit was fully read")
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { return len(p), nil }
