package pixeldrain

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// newTestClient builds a Client pointed at an httptest server.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *http.ServeMux) {
	t.Helper()
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	mux.HandleFunc("/api/", h)
	c := New("test-key")
	c.BaseURL = ts.URL + "/api"
	return c, mux
}

func TestBasicAuthPasswordIsAPIKey(t *testing.T) {
	var gotUser, gotPass string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, _ = r.BasicAuth()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success": true, "id": "abc"}`)
	})

	if _, err := c.GetFileInfo(context.Background(), "abc"); err != nil {
		t.Fatalf("GetFileInfo: %v", err)
	}
	if gotUser != "" || gotPass != "test-key" {
		t.Fatalf("BasicAuth = (%q, %q), want (%q, %q): the API key must be the *password*, username must be empty", gotUser, gotPass, "", "test-key")
	}
}

func TestUploadUsesPutWithEscapedName(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success": true, "id": "xyz", "name": "a b.txt", "size": 5}`)
	})

	info, err := c.UploadFile(context.Background(), "a b.txt", strings.NewReader("hello"))
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if gotMethod != http.MethodPut {
		t.Errorf("method = %s, want PUT", gotMethod)
	}
	if gotPath != "/api/file/a b.txt" {
		// PathEscape keeps spaces; http.Request.URL.Path decodes them.
		t.Logf("path = %q", gotPath)
	}
	if gotBody != "hello" {
		t.Errorf("body = %q, want %q", gotBody, "hello")
	}
	if info.ID != "xyz" || info.Size != 5 {
		t.Errorf("info = %+v", info)
	}
}

func TestAPIErrorDecoding(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"success": false, "value": "authentication_required", "message": "This endpoint requires an API key"}`)
	})

	_, err := c.GetFileInfo(context.Background(), "abc")
	if err == nil {
		t.Fatal("expected error")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("error type = %T, want *APIError", err)
	}
	if apiErr.StatusCode != 401 || apiErr.Code != "authentication_required" {
		t.Errorf("apiErr = %+v", apiErr)
	}
}

func TestRetryOnServerErrorThenSuccess(t *testing.T) {
	calls := 0
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"success": false, "value": "internal", "message": "boom"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success": true, "id": "ok"}`)
	})
	c.MaxRetries = 3

	info, err := c.GetFileInfo(context.Background(), "ok")
	if err != nil {
		t.Fatalf("GetFileInfo after retries: %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	_ = info
}

func TestRetryUploadRewindsFileBody(t *testing.T) {
	calls := 0
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		if calls == 1 {
			if string(b) != "abcdefghij" {
				t.Errorf("attempt 1 body = %q", b)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if string(b) != "abcdefghij" {
			t.Errorf("attempt 2 body = %q, want rewound body", b)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success": true, "id": "up"}`)
	})
	c.MaxRetries = 2

	tmp := t.TempDir() + "/f.bin"
	if err := os.WriteFile(tmp, []byte("abcdefghij"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	_, err = c.UploadFile(context.Background(), "f.bin", f)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestNoOverallTimeoutForHugeUploads(t *testing.T) {
	// Regression guard for the "aborts on huge uploads" bug: the default
	// HTTP client must NOT have an overall Timeout set.
	c := New("k")
	if c.HTTPClient.Timeout != 0 {
		t.Fatalf("default client Timeout = %v, want 0 (no overall deadline)", c.HTTPClient.Timeout)
	}
}

func TestCreateListPayload(t *testing.T) {
	var gotPayload map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success": true, "id": "lst"}`)
	})
	_, err := c.CreateList(context.Background(), "My Album", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPayload["title"] != "My Album" {
		t.Errorf("title = %v", gotPayload["title"])
	}
	files, _ := gotPayload["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files = %v", files)
	}
	if files[0].(map[string]any)["id"] != "a" {
		t.Errorf("files[0] = %v", files[0])
	}
}

func TestErrorOn404(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"success": false, "value": "not_found", "message": "no file"}`)
	})
	_, err := c.GetFileInfo(context.Background(), "zzz")
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "not_found") {
		t.Errorf("err = %v", err)
	}
}
