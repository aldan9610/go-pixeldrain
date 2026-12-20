// Package pixeldrain is a clean-room Go client for the public Pixeldrain API
// (https://pixeldrain.com/api).
//
// Authentication model (per the API documentation): the API key is sent as
// the *password* of HTTP Basic Auth; the username field is ignored by the
// server and can be empty. The PIXELDRAIN_API_KEY environment variable is
// the canonical way to provide the key; the --api-key flag overrides it.
package pixeldrain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBaseURL is the root of the Pixeldrain API.
const DefaultBaseURL = "https://pixeldrain.com/api"

// Version is the version of this client, reported in the User-Agent header.
const Version = "1.0.0"

// Response is the envelope every JSON endpoint returns. On failure the HTTP
// status is >= 400 and Value carries a stable machine-readable error code
// while Message carries a human-readable description.
type Response struct {
	Success bool            `json:"success"`
	Value   string          `json:"value,omitempty"`
	Message string          `json:"message,omitempty"`
	ID      string          `json:"id,omitempty"`
	Extra   json.RawMessage `json:"-"`
}

// APIError describes a non-2xx response from the Pixeldrain API.
type APIError struct {
	// StatusCode is the HTTP status code (>= 400).
	StatusCode int
	// Code is the stable machine-readable error code, e.g. "file_too_large".
	Code string
	// Message is the human-readable error message.
	Message string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("pixeldrain: %s (%d): %s", e.Code, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("pixeldrain: unexpected status %d: %s", e.StatusCode, e.Message)
}

// Client talks to the Pixeldrain API. The zero value is not usable; call New.
type Client struct {
	// BaseURL defaults to DefaultBaseURL. It must not have a trailing slash.
	BaseURL string

	// APIKey is the Pixeldrain API key. It is sent as the Basic Auth
	// password (the username is left empty because the server ignores it).
	APIKey string

	// HTTPClient defaults to a client tuned for large streaming transfers:
	// no overall request timeout, so multi-gigabyte uploads are never
	// aborted mid-flight by a deadline.
	HTTPClient *http.Client

	// UserAgent defaults to "pd/<version>".
	UserAgent string

	// MaxRetries is the number of automatic retries applied to idempotent
	// requests that fail on transient network errors or 5xx/429 responses.
	// Uploads (PUT with a rewindable body) are retried as well; see
	// UploadFile. Defaults to 4.
	MaxRetries int
}

// New returns a Client with sensible defaults for large file transfers.
func New(apiKey string) *Client {
	return &Client{
		BaseURL:   DefaultBaseURL,
		APIKey:    apiKey,
		UserAgent: "pd/" + Version,
		MaxRetries: 4,
		HTTPClient: &http.Client{
			// No overall Timeout: an overall deadline is what makes
			// huge uploads abort halfway. Per-request deadlines, when
			// needed, come from the context.
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          100,
				MaxIdleConnsPerHost:   10,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   15 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
				// Tune buffers so large streaming bodies make good
				// use of the connection without ballooning memory.
				ReadBufferSize:  64 * 1024,
				WriteBufferSize: 64 * 1024,
			},
		},
	}
}

// replayer is a request body that can be rewound for retries.
type replayer interface {
	io.Reader
	// rewind resets the body to its beginning so the request can be sent
	// again after a transient failure.
	rewind() error
}

// fileSection implements replayer on top of an *os.File: rewind seeks to 0.
type fileSection struct {
	r io.ReadSeeker
}

func (f *fileSection) Read(p []byte) (int, error) { return f.r.Read(p) }

func (f *fileSection) rewind() error {
	_, err := f.r.Seek(0, io.SeekStart)
	return err
}

// bytesSection implements replayer on top of an in-memory buffer.
type bytesSection struct {
	r io.Reader
	b []byte
}

func (b *bytesSection) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *bytesSection) rewind() error {
	b.r = bytes.NewReader(b.b)
	return nil
}

// newReplayer wraps a body for (re)transmission. It returns the replayer,
// the known content length (-1 when unknown) and any error. Seekable
// readers (e.g. *os.File) stream directly; others are buffered in memory.
func newReplayer(r io.Reader) (replayer, int64, error) {
	if rs, ok := r.(io.ReadSeeker); ok {
		size, err := rs.Seek(0, io.SeekEnd)
		if err != nil {
			return nil, -1, err
		}
		if _, err := rs.Seek(0, io.SeekStart); err != nil {
			return nil, -1, err
		}
		return &fileSection{r: rs}, size, nil
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, -1, err
	}
	br := &bytesSection{b: data}
	br.r = bytes.NewReader(data)
	return br, int64(len(data)), nil
}

// do executes a request, applying authentication, the User-Agent header and
// the retry policy for transient failures. body may implement replayer to
// support retrying uploads.
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	maxRetries := c.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}

	// If the body can be replayed, wrap it so retries can rewind it and
	// the request carries an explicit Content-Length (no chunked
	// encoding), matching what the API expects for PUT uploads.
	var rep replayer
	var sendBody io.Reader
	var contentLength int64 = -1
	if body != nil {
		var err error
		rep, contentLength, err = newReplayer(body)
		if err != nil {
			return nil, err
		}
		sendBody = rep
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			// Exponential backoff with a cap; respect cancellation.
			delay := time.Duration(1<<uint(attempt-1)) * time.Second
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			if rep != nil {
				if err := rep.rewind(); err != nil {
					return nil, fmt.Errorf("rewinding body for retry: %w", err)
				}
			}
		}

		req, err := c.newRequest(ctx, method, c.BaseURL+path, sendBody, contentType)
		if err != nil {
			return nil, err
		}
		if contentLength >= 0 {
			req.ContentLength = contentLength
		}
		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			lastErr = err
			continue // transient network problem: retry
		}
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return resp, nil
		case resp.StatusCode == http.StatusTooManyRequests,
			resp.StatusCode >= 500 && resp.StatusCode != http.StatusNotImplemented:
			// Transient server-side condition: drain and retry.
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = apiErrorFrom(resp)
			continue
		default:
			// Definitive client error: surface it immediately.
			return resp, apiErrorFrom(resp)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("pixeldrain: request failed after retries")
	}
	return nil, lastErr
}

// newRequest builds an *http.Request with auth and headers set.
func (c *Client) newRequest(ctx context.Context, method, rawurl string, body io.Reader, contentType string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawurl, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	ua := c.UserAgent
	if ua == "" {
		ua = "pd/" + Version
	}
	req.Header.Set("User-Agent", ua)
	// FIX (bug #1): Pixeldrain requires the API key to be the *password*
	// of Basic Auth; the username is ignored by the server. Passing it as
	// the username (what pd v0.9.4 did) yields 401 authentication_required.
	if c.APIKey != "" {
		req.SetBasicAuth("", c.APIKey)
	}
	return req, nil
}

func apiErrorFrom(resp *http.Response) *APIError {
	apiErr := &APIError{StatusCode: resp.StatusCode}
	var envelope struct {
		Value   string `json:"value"`
		Message string `json:"message"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err == nil && len(body) > 0 {
		if json.Unmarshal(body, &envelope) == nil {
			apiErr.Code = envelope.Value
			apiErr.Message = envelope.Message
		} else {
			apiErr.Message = strings.TrimSpace(string(body))
		}
	}
	return apiErr
}

// decode reads a JSON body into v and closes resp.
func decode(resp *http.Response, v any) error {
	defer resp.Body.Close()
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	if v == nil {
		return nil
	}
	return dec.Decode(v)
}

// FileInfo mirrors GET /file/{id}/info.
type FileInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Size           int64  `json:"size"`
	Views          int64  `json:"views"`
	BandwidthUsed  int64  `json:"bandwidth_used"`
	Downloads      int64  `json:"downloads"`
	DateUpload     string `json:"date_upload"`
	DateLastView   string `json:"date_last_view"`
	MimeType       string `json:"mime_type"`
	ThumbnailHref  string `json:"thumbnail_href"`
	HashSHA256     string `json:"hash_sha256"`
	Availability   string `json:"availability"`
	ShowAds        bool   `json:"show_ads"`
	CanEdit        bool   `json:"can_edit"`
	CanDownload    bool   `json:"can_download"`
	AllowVideoPlayer bool `json:"allow_video_player"`
	DetailHref     string `json:"detail_href"`
}

// UploadFile uploads a file via PUT /file/{name}, streaming the body.
// The reader must be an io.ReadSeeker (e.g. *os.File) for retries to work;
// non-seekable readers are buffered in memory. name is the remote display
// name (it is URL-escaped here). The returned FileInfo describes the file.
func (c *Client) UploadFile(ctx context.Context, name string, r io.Reader) (*FileInfo, error) {
	escaped := url.PathEscape(name)
	resp, err := c.do(ctx, http.MethodPut, "/file/"+escaped, r, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	var info FileInfo
	if err := decode(resp, &info); err != nil {
		return nil, fmt.Errorf("parsing upload response: %w", err)
	}
	return &info, nil
}

// GetFileInfo fetches metadata for one file ID.
func (c *Client) GetFileInfo(ctx context.Context, id string) (*FileInfo, error) {
	resp, err := c.do(ctx, http.MethodGet, "/file/"+url.PathEscape(id)+"/info", nil, "")
	if err != nil {
		return nil, err
	}
	var info FileInfo
	if err := decode(resp, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// DownloadFile GETs /file/{id} and returns the raw response; the caller
// must close the body.
func (c *Client) DownloadFile(ctx context.Context, id string) (*http.Response, error) {
	return c.do(ctx, http.MethodGet, "/file/"+url.PathEscape(id)+"?download", nil, "")
}

// DeleteFile removes a file owned by the authenticated user.
func (c *Client) DeleteFile(ctx context.Context, id string) error {
	resp, err := c.do(ctx, http.MethodDelete, "/file/"+url.PathEscape(id), nil, "")
	if err != nil {
		return err
	}
	return decode(resp, nil)
}

// ListInfo mirrors GET /list/{id}.
type ListInfo struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	DateCreated string    `json:"date_created"`
	FileCount  int        `json:"file_count"`
	CanEdit    bool       `json:"can_edit"`
	Files      []FileInfo `json:"files"`
}

// CreateList creates a list (album) via POST /list with the given file IDs.
func (c *Client) CreateList(ctx context.Context, title string, fileIDs []string) (*ListInfo, error) {
	payload := struct {
		Title string `json:"title"`
		Files []struct {
			ID string `json:"id"`
		} `json:"files"`
	}{Title: title}
	for _, id := range fileIDs {
		payload.Files = append(payload.Files, struct {
			ID string `json:"id"`
		}{ID: id})
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodPost, "/list", bytes.NewReader(buf), "application/json")
	if err != nil {
		return nil, err
	}
	var out ListInfo
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetList fetches a list with its files.
func (c *Client) GetList(ctx context.Context, id string) (*ListInfo, error) {
	resp, err := c.do(ctx, http.MethodGet, "/list/"+url.PathEscape(id), nil, "")
	if err != nil {
		return nil, err
	}
	var out ListInfo
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ErrNotFound is returned when a file or list does not exist.
var ErrNotFound = errors.New("pixeldrain: not found")

// GetUser returns GET /user for the key's owner.
func (c *Client) GetUser(ctx context.Context) (*UserInfo, error) {
	resp, err := c.do(ctx, http.MethodGet, "/user", nil, "")
	if err != nil {
		return nil, err
	}
	var u UserInfo
	if err := decode(resp, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// UserInfo mirrors GET /user.
type UserInfo struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
	CanUpload bool  `json:"can_upload"`
	StorageSpaceUsed int64 `json:"storage_space_used"`
	FileCount int64  `json:"file_count"`
}
