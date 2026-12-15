package docling

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"goretrieve/internal/parser"
)

const (
	defaultTimeout     = 300 * time.Second
	defaultPoll        = time.Second
	defaultMaxResponse = 256 << 20
)

var (
	// ErrTaskFailed reports a failed asynchronous Docling task.
	ErrTaskFailed = errors.New("docling task failed")
	// ErrResponseTooLarge reports a response exceeding MaxResponseBytes.
	ErrResponseTooLarge = errors.New("docling response exceeds size limit")
)

type client struct {
	endpoint    string
	apiKey      string
	mode        string
	httpClient  *http.Client
	timeout     time.Duration
	poll        time.Duration
	maxResponse int64
	options     map[string]any
	cache       bool
	cacheDir    string
}

func newClient(cfg parser.DoclingConfig) (*client, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		return nil, errors.New("docling: endpoint is not configured")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("docling: invalid endpoint %q", cfg.Endpoint)
	}

	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = "sync"
	}
	switch mode {
	case "sync", "async", "auto":
	default:
		return nil, fmt.Errorf("docling: invalid mode %q (want sync, async or auto)", cfg.Mode)
	}

	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	poll := time.Duration(cfg.PollIntervalMillis) * time.Millisecond
	if poll <= 0 {
		poll = defaultPoll
	}
	maxResponse := cfg.MaxResponseBytes
	if maxResponse <= 0 {
		maxResponse = defaultMaxResponse
	}

	options := make(map[string]any, len(cfg.Options)+3)
	for k, v := range cfg.Options {
		options[k] = v
	}
	// The block mapper needs the DoclingDocument JSON and the markdown twin;
	// both are fixed so downstream artifacts stay consistent.
	options["to_formats"] = []string{"json", "md"}
	if _, ok := options["include_images"]; !ok {
		options["include_images"] = true
	}
	if _, ok := options["image_export_mode"]; !ok {
		options["image_export_mode"] = "embedded"
	}

	cacheDir := strings.TrimSpace(cfg.CacheDir)
	if cacheDir == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			cacheDir = filepath.Join(dir, "goretrieve", "docling")
		} else {
			cacheDir = filepath.Join(os.TempDir(), "goretrieve-docling")
		}
	}

	return &client{
		endpoint:    endpoint,
		apiKey:      strings.TrimSpace(cfg.APIKey),
		mode:        mode,
		timeout:     timeout,
		poll:        poll,
		maxResponse: maxResponse,
		options:     options,
		cache:       cfg.CacheEnabled,
		cacheDir:    cacheDir,
		httpClient:  &http.Client{Timeout: timeout},
	}, nil
}

type conversion struct {
	Document *Document
	Markdown string
	Text     string
	Raw      json.RawMessage
}

func (c *client) convert(ctx context.Context, path string) (*conversion, error) {
	tctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	key, keyErr := c.cacheKey(path)
	if keyErr == nil {
		if cached, ok := c.loadCache(key); ok {
			if conv, err := c.validate(cached, path); err == nil {
				return conv, nil
			}
			c.removeCache(key)
		}
	}

	resp, err := c.fetch(tctx, path)
	if err != nil {
		return nil, err
	}
	conv, err := c.validate(resp, path)
	if err != nil {
		return nil, err
	}
	if keyErr == nil {
		c.storeCache(key, resp)
	}
	return conv, nil
}

func (c *client) fetch(ctx context.Context, path string) (*apiResponse, error) {
	switch c.mode {
	case "async":
		return c.convertAsync(ctx, path)
	case "auto":
		resp, err := c.convertSync(ctx, path)
		if err != nil && isMissingEndpoint(err) {
			return c.convertAsync(ctx, path)
		}
		return resp, err
	default:
		return c.convertSync(ctx, path)
	}
}

func (c *client) convertSync(ctx context.Context, path string) (*apiResponse, error) {
	var out apiResponse
	if err := c.postConvert(ctx, "/v1/convert/source", path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) convertAsync(ctx context.Context, path string) (*apiResponse, error) {
	var task taskResponse
	if err := c.postConvert(ctx, "/v1/convert/source/async", path, &task); err != nil {
		return nil, err
	}
	if task.TaskID == "" {
		return nil, errors.New("docling: async submit returned no task_id")
	}

	for {
		switch strings.ToLower(task.TaskStatus) {
		case "success":
			var out apiResponse
			if err := c.getJSON(ctx, "/v1/result/"+url.PathEscape(task.TaskID), &out); err != nil {
				return nil, err
			}
			return &out, nil
		case "failure", "skipped", "cancelled":
			return nil, fmt.Errorf("%w: status %q %s", ErrTaskFailed, task.TaskStatus, task.TaskMeta)
		}

		if err := sleepCtx(ctx, c.poll); err != nil {
			return nil, err
		}
		var status taskResponse
		if err := c.getJSON(ctx, "/v1/status/poll/"+url.PathEscape(task.TaskID), &status); err != nil {
			return nil, err
		}
		if status.TaskID == "" {
			status.TaskID = task.TaskID
		}
		task = status
	}
}

func (c *client) cacheKey(path string) (string, error) {
	if !c.cache {
		return "", errors.New("cache disabled")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	options, err := json.Marshal(c.options)
	if err != nil {
		return "", err
	}
	h.Write([]byte{0})
	io.WriteString(h, c.endpoint)
	h.Write([]byte{0})
	io.WriteString(h, c.apiKey)
	h.Write([]byte{0})
	h.Write(options)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (c *client) cachePath(key string) string {
	return filepath.Join(c.cacheDir, key+".json")
}

func (c *client) loadCache(key string) (*apiResponse, bool) {
	if !c.cache {
		return nil, false
	}
	data, err := os.ReadFile(c.cachePath(key))
	if err != nil {
		return nil, false
	}
	var resp apiResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, false
	}
	return &resp, true
}

func (c *client) storeCache(key string, resp *apiResponse) {
	if !c.cache {
		return
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.cacheDir, 0o755); err != nil {
		return
	}
	f, err := os.CreateTemp(c.cacheDir, ".tmp-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return
	}
	_ = os.Chmod(tmp, 0o644)
	if err := os.Rename(tmp, c.cachePath(key)); err != nil {
		os.Remove(tmp)
	}
}

func (c *client) removeCache(key string) {
	os.Remove(c.cachePath(key))
}

type apiResponse struct {
	Document struct {
		JSONContent json.RawMessage `json:"json_content"`
		Markdown    string          `json:"md_content"`
		Text        string          `json:"text_content"`
	} `json:"document"`
	Status string            `json:"status"`
	Errors []json.RawMessage `json:"errors"`
}

type taskResponse struct {
	TaskID     string          `json:"task_id"`
	TaskStatus string          `json:"task_status"`
	TaskMeta   json.RawMessage `json:"task_meta"`
}

func (c *client) validate(resp *apiResponse, path string) (*conversion, error) {
	switch strings.ToLower(strings.TrimSpace(resp.Status)) {
	case "success", "partial_success", "":
	default:
		return nil, fmt.Errorf("docling: conversion status %q: %s", resp.Status, errorsJSON(resp.Errors))
	}
	conv := &conversion{
		Markdown: resp.Document.Markdown,
		Text:     resp.Document.Text,
		Raw:      resp.Document.JSONContent,
	}
	if len(conv.Raw) > 0 && string(conv.Raw) != "null" {
		var doc Document
		if err := json.Unmarshal(conv.Raw, &doc); err != nil {
			return nil, fmt.Errorf("docling: decode DoclingDocument: %w", err)
		}
		conv.Document = &doc
	}
	if conv.Document == nil && strings.TrimSpace(conv.Text) == "" && strings.TrimSpace(conv.Markdown) == "" {
		return nil, &parser.NoTextError{Path: path, Format: "docling"}
	}
	return conv, nil
}

func errorsJSON(raw []json.RawMessage) string {
	if len(raw) == 0 {
		return "no error details"
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return "unreadable error details"
	}
	return string(b)
}

func (c *client) postConvert(ctx context.Context, apiPath, file string, out any) error {
	req, cleanup, err := c.newUploadRequest(ctx, apiPath, file)
	if err != nil {
		return err
	}
	defer cleanup()
	return c.doJSON(req, out)
}

func (c *client) getJSON(ctx context.Context, apiPath string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+apiPath, nil)
	if err != nil {
		return err
	}
	c.setHeaders(req)
	return c.doJSON(req, out)
}

func (c *client) newUploadRequest(ctx context.Context, apiPath, file string) (*http.Request, func(), error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { f.Close() }

	st, err := f.Stat()
	if err != nil {
		cleanup()
		return nil, nil, err
	}

	options, err := json.Marshal(c.options)
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("docling: encode options: %w", err)
	}
	filename, err := json.Marshal(filepath.Base(file))
	if err != nil {
		cleanup()
		return nil, nil, err
	}

	prefix := `{"options":` + string(options) + `,"sources":[{"kind":"file","base64_string":"`
	suffix := `","filename":` + string(filename) + `}]}`
	body := io.MultiReader(
		strings.NewReader(prefix),
		&base64FileReader{r: f},
		strings.NewReader(suffix),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+apiPath, body)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	req.ContentLength = int64(len(prefix)) + int64(base64.StdEncoding.EncodedLen(int(st.Size()))) + int64(len(suffix))
	c.setHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	return req, cleanup, nil
}

func (c *client) setHeaders(req *http.Request) {
	if c.apiKey != "" {
		req.Header.Set("X-Api-Key", c.apiKey)
	}
	req.Header.Set("Accept", "application/json")
}

func (c *client) doJSON(req *http.Request, out any) error {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("docling: request failed: %w", err)
	}
	defer resp.Body.Close()

	data, err := readLimited(resp.Body, c.maxResponse)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &statusError{
			Code:   resp.StatusCode,
			Status: resp.Status,
			Body:   truncate(data, 2048),
		}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("docling: decode response: %w", err)
	}
	return nil
}

type statusError struct {
	Code   int
	Status string
	Body   string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("docling: HTTP %s: %s", e.Status, e.Body)
}

func isMissingEndpoint(err error) bool {
	var se *statusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	}
	return false
}

type responseTooLargeError struct {
	Limit int64
}

func (e *responseTooLargeError) Error() string {
	return fmt.Sprintf("%v: limit %d bytes", ErrResponseTooLarge, e.Limit)
}

func (e *responseTooLargeError) Unwrap() error { return ErrResponseTooLarge }

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &responseTooLargeError{Limit: limit}
	}
	return data, nil
}

func truncate(data []byte, n int) string {
	s := strings.TrimSpace(string(data))
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// base64FileReader streams base64-encoded file contents without buffering the
// whole file. Full chunks are multiples of three bytes so encoded chunks
// concatenate into one valid base64 string; only the final chunk is padded.
type base64FileReader struct {
	r       io.Reader
	raw     [48 * 1024]byte
	encoded [64 * 1024]byte
	out     []byte
	after   error // error to return after the current encoded chunk drains
	pending error // terminal error to return on the next Read
}

func (b *base64FileReader) Read(p []byte) (int, error) {
	if len(b.out) > 0 {
		n := copy(p, b.out)
		b.out = b.out[n:]
		if len(b.out) == 0 && b.after != nil {
			b.pending = b.after
			b.after = nil
		}
		return n, nil
	}
	if b.pending != nil {
		err := b.pending
		b.pending = nil
		if err == io.ErrUnexpectedEOF {
			err = io.EOF
		}
		return 0, err
	}

	n, err := io.ReadFull(b.r, b.raw[:])
	if n > 0 {
		size := base64.StdEncoding.EncodedLen(n)
		b.out = b.encoded[:size]
		base64.StdEncoding.Encode(b.out, b.raw[:n])
		if err != nil {
			b.after = err
		}
		m := copy(p, b.out)
		b.out = b.out[m:]
		if len(b.out) == 0 && b.after != nil {
			b.pending = b.after
			b.after = nil
		}
		return m, nil
	}
	if err != nil {
		if err == io.ErrUnexpectedEOF {
			err = io.EOF
		}
		return 0, err
	}
	return 0, io.EOF
}
