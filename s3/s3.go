// Package s3 is a depot.Store in an S3 bucket: Amazon S3 or an
// S3-compatible service such as Hetzner Object Storage, Backblaze B2 or
// MinIO.
//
// It has its own small client on the standard library: Signature Version 4,
// PUT, GET (with ranges), HEAD, DELETE and ListObjectsV2, multipart uploads
// for large blobs, and retries with backoff on server errors and
// throttling. It also implements depot.Presigner, and depot.BatchDeleter
// with DeleteObjects.
//
// Put sends blobs up to Config.PartSize in one request and larger ones as a
// multipart upload, which becomes visible only when it completes, so both
// are atomic. PutNew uses the conditional header If-None-Match: *, which
// the service must support (AWS since 2024, MinIO). On a service without
// it, PutNew would overwrite: check with the live tests before relying on
// it for locks. If a PutNew is retried after a lost response and the retry
// finds the name taken, one HEAD decides whether the blob there is ours
// (same ETag as the bytes sent), so a lost response does not turn a
// success into ErrExists.
package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/internal/blobio"
)

// Part sizes for multipart uploads. S3 needs at least 5 MiB per part
// (except the last) and allows at most 10000 parts.
const (
	DefaultPartSize = 16 << 20
	MinPartSize     = 5 << 20
	maxParts        = 10000

	// DefaultConcurrency is the default for Config.Concurrency.
	DefaultConcurrency = 4
)

// Config describes a bucket and the credentials for it.
type Config struct {
	// Endpoint is the service's base URL, such as
	// "https://fsn1.your-objectstorage.com" (Hetzner),
	// "https://s3.eu-central-003.backblazeb2.com" (B2) or
	// "http://localhost:9000" (MinIO). Empty means Amazon S3 in Region.
	// Use https except for a local test server: http sends the data
	// unencrypted (the credentials themselves are never sent, only
	// signatures).
	Endpoint string
	// Region, such as "eu-central-1", "fsn1" or "us-east-1". Required: it
	// is part of every signature.
	Region string
	// Bucket name. Required.
	Bucket string
	// PathStyle puts the bucket into the path (https://host/bucket/name)
	// instead of the host name (https://bucket.host/name). MinIO needs it;
	// AWS, Hetzner and B2 work either way. Bucket names with dots need it
	// over https.
	PathStyle bool
	// Prefix, if set, is put before every name with a '/' in between, so
	// several stores can share a bucket. It must be a valid depot name of
	// at most depot.MaxPrefixLength bytes.
	Prefix string

	// AccessKeyID and SecretAccessKey are the credentials; SessionToken
	// is only for temporary AWS credentials.
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string

	// PartSize is the size of the parts of multipart uploads, and the
	// largest blob sent in a single request. Default DefaultPartSize,
	// at least MinPartSize.
	PartSize int64
	// Concurrency is how many parts of one multipart upload are sent at
	// the same time. Default DefaultConcurrency; 1 sends them one after
	// another. Each part in flight is held in memory, so a large Put uses
	// up to Concurrency × PartSize bytes (64 MiB by default), and a Put
	// of a blob up to PartSize uses PartSize at most.
	Concurrency int
	// MaxAttempts is how often a request is tried when the service fails
	// with a server error, throttling or a network error. Default 5.
	MaxAttempts int
	// HTTPClient, if set, is used for all requests; default
	// http.DefaultClient. Do not set a short Timeout on it: it limits
	// whole uploads and downloads. Contexts limit requests instead.
	HTTPClient *http.Client
}

// String shows the configuration without the secret key and session
// token, so a Config can be logged.
func (c Config) String() string {
	return fmt.Sprintf("s3.Config{Endpoint: %q, Region: %q, Bucket: %q, PathStyle: %t, Prefix: %q, AccessKeyID: %q, SecretAccessKey: %s, SessionToken: %s, PartSize: %d, Concurrency: %d, MaxAttempts: %d}",
		c.Endpoint, c.Region, c.Bucket, c.PathStyle, c.Prefix, c.AccessKeyID,
		redact(c.SecretAccessKey), redact(c.SessionToken), c.PartSize, c.Concurrency, c.MaxAttempts)
}

// GoString is String, so %#v redacts too.
func (c Config) GoString() string { return c.String() }

func redact(s string) string {
	if s == "" {
		return `""`
	}
	return "[REDACTED]"
}

// Store is a depot.Store in an S3 bucket.
type Store struct {
	base      *url.URL // scheme and host, with the bucket in the host or path
	pathStyle bool
	bucket    string
	prefix    string // "" or Prefix + "/"
	signer    signer
	client    *http.Client
	partSize  int64
	conc      int
	attempts  int
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

var (
	_ depot.Store     = (*Store)(nil)
	_ depot.Presigner = (*Store)(nil)

	_ depot.BatchDeleter = (*Store)(nil)
)

// New returns a store for the bucket. It does not contact the service;
// errors in the credentials or the bucket show on the first request.
func New(cfg Config) (*Store, error) {
	if cfg.Region == "" {
		return nil, errors.New("s3: Region is required")
	}
	if err := validBucket(cfg.Bucket); err != nil {
		return nil, err
	}
	if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, errors.New("s3: AccessKeyID and SecretAccessKey are required")
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return nil, errors.New("s3: Endpoint must be an http or https URL without path, query or user info")
	}
	base := &url.URL{Scheme: u.Scheme, Host: u.Host}
	if !cfg.PathStyle {
		base.Host = cfg.Bucket + "." + u.Host
	}
	prefix := ""
	if cfg.Prefix != "" {
		if err := depot.ValidName(cfg.Prefix); err != nil {
			return nil, fmt.Errorf("s3: Prefix: %w", err)
		}
		if len(cfg.Prefix) > depot.MaxPrefixLength {
			return nil, fmt.Errorf("s3: Prefix longer than %d bytes", depot.MaxPrefixLength)
		}
		prefix = cfg.Prefix + "/"
	}
	partSize := cfg.PartSize
	if partSize == 0 {
		partSize = DefaultPartSize
	}
	if partSize < MinPartSize {
		return nil, fmt.Errorf("s3: PartSize must be at least %d", MinPartSize)
	}
	conc := cfg.Concurrency
	if conc == 0 {
		conc = DefaultConcurrency
	}
	if conc < 0 {
		return nil, errors.New("s3: Concurrency must not be negative")
	}
	attempts := cfg.MaxAttempts
	if attempts <= 0 {
		attempts = 5
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	return &Store{
		base:      base,
		pathStyle: cfg.PathStyle,
		bucket:    cfg.Bucket,
		prefix:    prefix,
		signer: signer{
			accessKey:    cfg.AccessKeyID,
			secretKey:    cfg.SecretAccessKey,
			sessionToken: cfg.SessionToken,
			region:       cfg.Region,
			service:      "s3",
		},
		client:   client,
		partSize: partSize,
		conc:     conc,
		attempts: attempts,
		now:      time.Now,
		sleep:    sleepCtx,
	}, nil
}

// validBucket checks the S3 bucket naming rules that matter for building
// URLs: 3 to 63 lower-case letters, digits, '.' and '-'.
func validBucket(b string) error {
	if len(b) < 3 || len(b) > 63 {
		return errors.New("s3: Bucket must have 3 to 63 characters")
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '.' || c == '-') {
			return fmt.Errorf("s3: Bucket %q: only a-z, 0-9, '.' and '-' allowed", b)
		}
	}
	return nil
}

// objectURL returns the URL of the object key (already prefixed), or of
// the bucket for key "".
func (s *Store) objectURL(key string, query url.Values) *url.URL {
	u := *s.base
	if s.pathStyle {
		u.Path = "/" + s.bucket + "/" + key
	} else {
		u.Path = "/" + key
	}
	if query != nil {
		u.RawQuery = query.Encode()
	}
	return &u
}

// Put implements depot.Store.
func (s *Store) Put(ctx context.Context, name string, r io.Reader, size int64, opts *depot.PutOptions) error {
	return s.put(ctx, name, r, size, opts, false)
}

// PutNew implements depot.Store.
func (s *Store) PutNew(ctx context.Context, name string, r io.Reader, size int64, opts *depot.PutOptions) error {
	return s.put(ctx, name, r, size, opts, true)
}

func (s *Store) put(ctx context.Context, name string, r io.Reader, size int64, opts *depot.PutOptions, exclusive bool) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	if err := depot.CheckPutOptions(opts); err != nil {
		return err
	}
	if size < 0 && size != depot.UnknownSize {
		return fmt.Errorf("s3: invalid size %d", size)
	}
	r = blobio.WithContext(ctx, blobio.Exact(r, size))
	partSize := s.partSize
	if size > 0 {
		// Grow parts so that a known size fits into maxParts.
		partSize = max(partSize, (size+maxParts-1)/maxParts)
	}
	if size >= 0 && size <= partSize {
		buf := bytes.NewBuffer(make([]byte, 0, size))
		if _, err := buf.ReadFrom(r); err != nil {
			return fmt.Errorf("s3: put %q: %w", name, err)
		}
		return s.putObject(ctx, name, buf.Bytes(), opts, exclusive)
	}
	// Read the first part; a blob of unknown size that fits goes in one
	// request after all.
	first := make([]byte, partSize)
	n, err := io.ReadFull(r, first)
	switch {
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		return s.putObject(ctx, name, first[:n], opts, exclusive)
	case err != nil:
		return fmt.Errorf("s3: put %q: %w", name, err)
	}
	return s.multipart(ctx, name, first, r, opts, exclusive)
}

// putHeaders sets the headers for a new object from opts.
func putHeaders(h http.Header, opts *depot.PutOptions, exclusive bool) {
	if exclusive {
		h.Set("If-None-Match", "*")
	}
	if opts == nil {
		return
	}
	if opts.ContentType != "" {
		h.Set("Content-Type", opts.ContentType)
	}
	for k, v := range opts.Metadata {
		h.Set("X-Amz-Meta-"+k, v)
	}
}

func (s *Store) putObject(ctx context.Context, name string, body []byte, opts *depot.PutOptions, exclusive bool) error {
	h := http.Header{}
	putHeaders(h, opts, exclusive)
	resp, err := s.do(ctx, request{method: "PUT", key: s.prefix + name, header: h, body: body})
	if err != nil {
		if exclusive && refusedAfterRetry(err, http.StatusPreconditionFailed, "") {
			sum := md5.Sum(body)
			return s.confirmPut(ctx, name, hex.EncodeToString(sum[:]), err, exclusive)
		}
		return putError(name, err, exclusive)
	}
	resp.Body.Close()
	return nil
}

// refusedAfterRetry reports whether err is a response with the status (or,
// if code is set, the error code) that followed an attempt which may have
// been carried out already. Then the refusal can be about our own write:
// the first attempt stored the object, its response was lost, and the
// retry found the name taken (412) or the multipart upload completed
// (NoSuchUpload).
func refusedAfterRetry(err error, status int, code string) bool {
	var se *Error
	if !errors.As(err, &se) || !se.retried {
		return false
	}
	return se.StatusCode == status || code != "" && se.Code == code
}

// confirmPut decides a write refused after a retry (err): if the object now
// has the ETag that our bytes give (etag), an earlier attempt stored it and
// the write succeeded. Otherwise err stands. The check costs one HEAD and
// only runs on this rare path.
//
// A different writer that stored the very same bytes in between is
// indistinguishable from our own attempt; for locks, that means the same
// content, which is why lock blobs should hold an owner id.
func (s *Store) confirmPut(ctx context.Context, name, etag string, err error, exclusive bool) error {
	info, serr := s.Stat(ctx, name)
	switch {
	case serr == nil && strings.EqualFold(info.ETag, etag):
		return nil
	case serr == nil || errors.Is(serr, depot.ErrNotFound):
		return putError(name, err, exclusive)
	}
	return fmt.Errorf("s3: put %q: a retried request was refused (%v) and the check whether an earlier attempt stored the blob failed: %w", name, err, serr)
}

// multipartETag is the ETag S3 gives a multipart upload of parts with the
// MD5 sums sums: the MD5 of the concatenated binary sums, "-", the number
// of parts.
func multipartETag(sums [][md5.Size]byte) string {
	h := md5.New()
	for _, s := range sums {
		h.Write(s[:])
	}
	return hex.EncodeToString(h.Sum(nil)) + "-" + strconv.Itoa(len(sums))
}

// putError turns a failed conditional write into depot.ErrExists.
func putError(name string, err error, exclusive bool) error {
	var se *Error
	if exclusive && errors.As(err, &se) && se.StatusCode == http.StatusPreconditionFailed {
		return fmt.Errorf("s3: %q: %w", name, depot.ErrExists)
	}
	return fmt.Errorf("s3: put %q: %w", name, err)
}

// Get implements depot.Store.
func (s *Store) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	return s.GetRange(ctx, name, 0, -1)
}

// GetRange implements depot.Store.
func (s *Store) GetRange(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if err := check(ctx, name); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, fmt.Errorf("s3: negative offset %d", offset)
	}
	if length == 0 {
		if _, err := s.Stat(ctx, name); err != nil {
			return nil, err
		}
		return blobio.Empty(), nil
	}
	h := http.Header{}
	if offset > 0 || length > 0 {
		rng := "bytes=" + strconv.FormatInt(offset, 10) + "-"
		if length > 0 {
			rng += strconv.FormatInt(offset+length-1, 10)
		}
		h.Set("Range", rng)
	}
	resp, err := s.do(ctx, request{method: "GET", key: s.prefix + name, header: h, stream: true})
	if err != nil {
		var se *Error
		if errors.As(err, &se) && se.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			return blobio.Empty(), nil // offset at or past the end
		}
		return nil, objectError("get", name, err)
	}
	var body io.Reader = resp.Body
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if start, ok := contentRangeStart(resp.Header.Get("Content-Range")); !ok || start != offset {
			resp.Body.Close()
			return nil, fmt.Errorf("s3: get %q: unexpected Content-Range %q", name, resp.Header.Get("Content-Range"))
		}
	case http.StatusOK:
		// The service ignored the range: skip to it here.
		if offset > 0 {
			if _, err := io.CopyN(io.Discard, body, offset); err != nil {
				resp.Body.Close()
				if err == io.EOF {
					return blobio.Empty(), nil
				}
				return nil, fmt.Errorf("s3: get %q: %w", name, err)
			}
		}
	}
	if length > 0 {
		body = io.LimitReader(body, length)
	}
	return &blobio.ReadCloser{Reader: blobio.WithContext(ctx, body), CloseFunc: resp.Body.Close}, nil
}

// contentRangeStart parses the first byte of "bytes 10-19/100".
func contentRangeStart(cr string) (int64, bool) {
	rest, ok := strings.CutPrefix(cr, "bytes ")
	if !ok {
		return 0, false
	}
	start, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(start, 10, 64)
	return n, err == nil
}

// Stat implements depot.Store.
func (s *Store) Stat(ctx context.Context, name string) (depot.Info, error) {
	if err := check(ctx, name); err != nil {
		return depot.Info{}, err
	}
	resp, err := s.do(ctx, request{method: "HEAD", key: s.prefix + name})
	if err != nil {
		return depot.Info{}, objectError("stat", name, err)
	}
	resp.Body.Close()
	info := depot.Info{
		Name:        name,
		Size:        resp.ContentLength,
		ContentType: resp.Header.Get("Content-Type"),
		ETag:        strings.Trim(resp.Header.Get("ETag"), `"`),
	}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		info.ModTime = t
	}
	for k, vs := range resp.Header {
		if meta, ok := strings.CutPrefix(strings.ToLower(k), "x-amz-meta-"); ok && len(vs) > 0 {
			if info.Metadata == nil {
				info.Metadata = map[string]string{}
			}
			info.Metadata[meta] = vs[0]
		}
	}
	return info, nil
}

// Delete implements depot.Store.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	resp, err := s.do(ctx, request{method: "DELETE", key: s.prefix + name})
	if err != nil {
		if errors.Is(objectError("", name, err), depot.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("s3: delete %q: %w", name, err)
	}
	resp.Body.Close()
	return nil
}

// PresignGet implements depot.Presigner.
func (s *Store) PresignGet(ctx context.Context, name string, expires time.Duration) (string, error) {
	if err := s.checkPresign(ctx, name, expires); err != nil {
		return "", err
	}
	return s.signer.presign("GET", s.objectURL(s.prefix+name, nil), nil, expires, s.now()).String(), nil
}

// PresignPut implements depot.Presigner.
func (s *Store) PresignPut(ctx context.Context, name string, expires time.Duration, opts *depot.PutOptions) (string, error) {
	if err := s.checkPresign(ctx, name, expires); err != nil {
		return "", err
	}
	if err := depot.CheckPutOptions(opts); err != nil {
		return "", err
	}
	h := http.Header{}
	if opts != nil {
		if len(opts.Metadata) > 0 {
			return "", fmt.Errorf("%w: metadata is not supported in presigned uploads", depot.ErrInvalidOptions)
		}
		if opts.ContentType != "" {
			h.Set("Content-Type", opts.ContentType)
		}
	}
	return s.signer.presign("PUT", s.objectURL(s.prefix+name, nil), h, expires, s.now()).String(), nil
}

// maxPresign is the longest validity SigV4 allows.
const maxPresign = 7 * 24 * time.Hour

func (s *Store) checkPresign(ctx context.Context, name string, expires time.Duration) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	if expires < time.Second || expires > maxPresign {
		return fmt.Errorf("s3: presigned URLs must be valid for 1 second to 7 days, not %v", expires)
	}
	return nil
}

func check(ctx context.Context, name string) error {
	if err := depot.ValidName(name); err != nil {
		return err
	}
	return ctx.Err()
}

// objectError maps a missing object to depot.ErrNotFound. A missing bucket
// stays an *Error (NoSuchBucket), except for HEAD, which has no body to
// tell them apart.
func objectError(op, name string, err error) error {
	var se *Error
	if errors.As(err, &se) && se.StatusCode == http.StatusNotFound &&
		(se.Code == "" || se.Code == "NoSuchKey" || se.Code == "NotFound") {
		return fmt.Errorf("s3: %q: %w", name, depot.ErrNotFound)
	}
	return fmt.Errorf("s3: %s %q: %w", op, name, err)
}

func payloadHash(body []byte) string {
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:])
}

func cloneHeader(h http.Header) http.Header {
	if h == nil {
		return http.Header{}
	}
	return maps.Clone(h)
}
