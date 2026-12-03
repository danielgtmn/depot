// Package azblob is a depot.Store in an Azure Blob Storage container, or
// in an emulator such as Azurite.
//
// It has its own small client on the standard library: Shared Key and SAS
// authorization, Put Blob, Put Block and Put Block List, Get Blob (with
// ranges), Get Blob Properties, Delete Blob and List Blobs, and retries
// with backoff on server errors and throttling. With a Shared Key it also
// implements depot.Presigner with service SAS URLs.
//
// Put sends blobs up to Config.BlockSize with one Put Blob, and larger ones
// as blocks that become visible only when Put Block List commits them, so
// both are atomic. Blocks of a Put that fails stay uncommitted and
// invisible; Azure discards them after seven days. PutNew sends
// If-None-Match: * with the request that makes the blob visible. That
// request also sets the blob's Content-MD5, so if a PutNew is retried after
// a lost response and the retry finds the name taken, one HEAD decides
// whether the blob there is ours.
//
// Azure keeps one set of uncommitted blocks per name and drops it when a
// blob of that name is written or deleted. So of several Puts of one large
// blob at the same time, the first to commit wins and the others fail
// (Error code InvalidBlockList) without storing anything. Small blobs, and
// PutNew, do not have this: the losers of PutNew get depot.ErrExists.
//
// Every request names one API version, APIVersion.
//
// Azure allows only C# identifiers as metadata names, so a key such as
// "content-hash" is stored as "content_hash", and a key starting with a
// digit or '-' gets a leading '_'. Stat turns the names back.
package azblob

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/internal/blobio"
)

// APIVersion is the Blob service version sent as x-ms-version with every
// request and used for SAS URLs.
const APIVersion = "2024-11-04"

// Block sizes. Azure allows up to 50000 blocks per blob.
const (
	DefaultBlockSize = 16 << 20
	MinBlockSize     = 1 << 20
	MaxBlockSize     = 4000 << 20
	maxBlocks        = 50000
)

// Config describes a container and the credentials for it.
type Config struct {
	// Account is the storage account name. Required.
	Account string
	// Endpoint is the Blob service's base URL. Empty means
	// "https://<Account>.blob.core.windows.net". Set it for other clouds
	// (such as "https://<Account>.blob.core.chinacloudapi.cn") or for an
	// emulator ("http://127.0.0.1:10000/devstoreaccount1" for Azurite).
	// Use https except for a local test server: http sends the data
	// unencrypted.
	Endpoint string
	// Container name. Required. The container must exist.
	Container string
	// Prefix, if set, is put before every name with a '/' in between, so
	// several stores can share a container. It must be a valid depot name
	// of at most depot.MaxPrefixLength bytes.
	Prefix string

	// SharedKey is the account key (base64, as shown by Azure). SASToken
	// is a shared access signature for the container or the account, the
	// query string with or without the leading '?'. Set exactly one. Only
	// a store with a SharedKey can presign URLs.
	SharedKey string
	SASToken  string

	// BlockSize is the size of the blocks of large uploads, and the
	// largest blob sent in a single request. Default DefaultBlockSize,
	// MinBlockSize to MaxBlockSize. Each running Put holds one block in
	// memory.
	BlockSize int64
	// MaxAttempts is how often a request is tried when the service fails
	// with a server error, throttling or a network error. Default 5.
	MaxAttempts int
	// HTTPClient, if set, is used for all requests; default
	// http.DefaultClient. Do not set a short Timeout on it: it limits
	// whole uploads and downloads. Contexts limit requests instead.
	HTTPClient *http.Client
}

// String shows the configuration without the shared key and the SAS
// token, so a Config can be logged.
func (c Config) String() string {
	return fmt.Sprintf("azblob.Config{Account: %q, Endpoint: %q, Container: %q, Prefix: %q, SharedKey: %s, SASToken: %s, BlockSize: %d, MaxAttempts: %d}",
		c.Account, c.Endpoint, c.Container, c.Prefix, redact(c.SharedKey), redact(c.SASToken), c.BlockSize, c.MaxAttempts)
}

// GoString is String, so %#v redacts too.
func (c Config) GoString() string { return c.String() }

func redact(s string) string {
	if s == "" {
		return `""`
	}
	return "[REDACTED]"
}

// Store is a depot.Store in an Azure Blob Storage container.
type Store struct {
	base      *url.URL // the endpoint, path without trailing '/'
	account   string
	container string
	prefix    string     // "" or Prefix + "/"
	key       *sharedKey // nil with a SAS token
	sasToken  string     // encoded query, without '?'
	client    *http.Client
	blockSize int64
	pageSize  int
	attempts  int
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

var (
	_ depot.Store     = (*Store)(nil)
	_ depot.Presigner = (*Store)(nil)
)

// New returns a store for the container. It does not contact the
// service; errors in the credentials or the container show on the first
// request.
func New(cfg Config) (*Store, error) {
	if err := validAccount(cfg.Account); err != nil {
		return nil, err
	}
	if err := validContainer(cfg.Container); err != nil {
		return nil, err
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://" + cfg.Account + ".blob.core.windows.net"
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil || u.RawPath != "" {
		return nil, errors.New("azblob: Endpoint must be an http or https URL without query or user info")
	}
	base := &url.URL{Scheme: u.Scheme, Host: u.Host, Path: strings.TrimSuffix(u.Path, "/")}
	s := &Store{
		base:      base,
		account:   cfg.Account,
		container: cfg.Container,
		pageSize:  5000,
		now:       time.Now,
		sleep:     sleepCtx,
	}
	switch {
	case cfg.SharedKey != "" && cfg.SASToken != "":
		return nil, errors.New("azblob: set SharedKey or SASToken, not both")
	case cfg.SharedKey != "":
		key, err := base64.StdEncoding.DecodeString(cfg.SharedKey)
		if err != nil || len(key) == 0 {
			return nil, errors.New("azblob: SharedKey is not valid base64")
		}
		s.key = &sharedKey{account: cfg.Account, key: key}
	case cfg.SASToken != "":
		q, err := url.ParseQuery(strings.TrimPrefix(cfg.SASToken, "?"))
		if err != nil || q.Get("sig") == "" {
			return nil, errors.New("azblob: SASToken is not a SAS query string with a signature")
		}
		s.sasToken = q.Encode()
	default:
		return nil, errors.New("azblob: SharedKey or SASToken is required")
	}
	if cfg.Prefix != "" {
		if err := depot.ValidName(cfg.Prefix); err != nil {
			return nil, fmt.Errorf("azblob: Prefix: %w", err)
		}
		if len(cfg.Prefix) > depot.MaxPrefixLength {
			return nil, fmt.Errorf("azblob: Prefix longer than %d bytes", depot.MaxPrefixLength)
		}
		s.prefix = cfg.Prefix + "/"
	}
	s.blockSize = cfg.BlockSize
	if s.blockSize == 0 {
		s.blockSize = DefaultBlockSize
	}
	if s.blockSize < MinBlockSize || s.blockSize > MaxBlockSize {
		return nil, fmt.Errorf("azblob: BlockSize must be %d to %d", MinBlockSize, MaxBlockSize)
	}
	s.attempts = cfg.MaxAttempts
	if s.attempts <= 0 {
		s.attempts = 5
	}
	s.client = cfg.HTTPClient
	if s.client == nil {
		s.client = http.DefaultClient
	}
	return s, nil
}

// validAccount checks Azure's rule for account names: 3 to 24 lower-case
// letters and digits.
func validAccount(a string) error {
	if len(a) < 3 || len(a) > 24 {
		return errors.New("azblob: Account must have 3 to 24 characters")
	}
	for i := 0; i < len(a); i++ {
		if c := a[i]; !('a' <= c && c <= 'z' || '0' <= c && c <= '9') {
			return fmt.Errorf("azblob: Account %q: only a-z and 0-9 allowed", a)
		}
	}
	return nil
}

// validContainer checks Azure's rules for container names: 3 to 63
// lower-case letters, digits and '-', starting and ending with a letter or
// digit, no "--".
func validContainer(c string) error {
	if len(c) < 3 || len(c) > 63 {
		return errors.New("azblob: Container must have 3 to 63 characters")
	}
	if c[0] == '-' || c[len(c)-1] == '-' || strings.Contains(c, "--") {
		return fmt.Errorf("azblob: Container %q: '-' only between letters or digits", c)
	}
	for i := 0; i < len(c); i++ {
		if ch := c[i]; !('a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || ch == '-') {
			return fmt.Errorf("azblob: Container %q: only a-z, 0-9 and '-' allowed", c)
		}
	}
	return nil
}

// url returns the URL of the blob (already prefixed), or of the container
// for blob "", with the query and the SAS token. Valid names and container
// names need no escaping.
func (s *Store) url(blob string, query url.Values) *url.URL {
	u := *s.base
	u.Path += "/" + s.container
	if blob != "" {
		u.Path += "/" + blob
	}
	q := query.Encode()
	if s.sasToken != "" {
		if q != "" {
			q += "&"
		}
		q += s.sasToken
	}
	u.RawQuery = q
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
		return fmt.Errorf("azblob: invalid size %d", size)
	}
	r = blobio.WithContext(ctx, blobio.Exact(r, size))
	blockSize := s.blockSize
	if size > 0 {
		// Grow blocks so that a known size fits into maxBlocks.
		blockSize = max(blockSize, (size+maxBlocks-1)/maxBlocks)
	}
	if size >= 0 && size <= blockSize {
		buf := bytes.NewBuffer(make([]byte, 0, size))
		if _, err := buf.ReadFrom(r); err != nil {
			return fmt.Errorf("azblob: put %q: %w", name, err)
		}
		return s.putBlob(ctx, name, buf.Bytes(), opts, exclusive)
	}
	// Read the first block; a blob of unknown size that fits goes in one
	// request after all.
	first := make([]byte, blockSize)
	n, err := io.ReadFull(r, first)
	switch {
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		return s.putBlob(ctx, name, first[:n], opts, exclusive)
	case err != nil:
		return fmt.Errorf("azblob: put %q: %w", name, err)
	}
	return s.putBlocks(ctx, name, first, r, opts, exclusive)
}

// putHeaders sets the headers for a new blob from opts, with the MD5 of
// its content, which Azure keeps as the Content-MD5 property.
func putHeaders(h http.Header, opts *depot.PutOptions, exclusive bool, sum []byte) {
	h.Set("X-Ms-Blob-Content-Md5", base64.StdEncoding.EncodeToString(sum))
	if exclusive {
		h.Set("If-None-Match", "*")
	}
	if opts == nil {
		return
	}
	if opts.ContentType != "" {
		h.Set("X-Ms-Blob-Content-Type", opts.ContentType)
	}
	for k, v := range opts.Metadata {
		h.Set("X-Ms-Meta-"+metaName(k), v)
	}
}

// metaName turns a depot metadata key (a-z, 0-9, '-') into a C#
// identifier, which Azure needs: '-' becomes '_', and a key that starts
// with a digit or '-' gets a leading '_'. metaKey reverses it.
func metaName(key string) string {
	n := strings.ReplaceAll(key, "-", "_")
	if c := key[0]; '0' <= c && c <= '9' || c == '-' {
		n = "_" + n
	}
	return n
}

func metaKey(name string) string {
	name = strings.ToLower(name)
	if rest, ok := strings.CutPrefix(name, "_"); ok && rest != "" {
		name = rest
	}
	return strings.ReplaceAll(name, "_", "-")
}

func (s *Store) putBlob(ctx context.Context, name string, body []byte, opts *depot.PutOptions, exclusive bool) error {
	sum := md5.Sum(body)
	h := http.Header{"X-Ms-Blob-Type": {"BlockBlob"}}
	putHeaders(h, opts, exclusive, sum[:])
	resp, err := s.do(ctx, request{method: "PUT", blob: s.prefix + name, header: h, body: body})
	if err != nil {
		return s.commitError(ctx, name, err, exclusive, sum[:])
	}
	resp.Body.Close()
	return nil
}

// commitError handles a failed request that would have made the blob
// visible (Put Blob or Put Block List). For PutNew, a refusal can mean
// three things:
//
//   - The name is taken (409 BlobAlreadyExists or 412): depot.ErrExists.
//   - Another writer committed first and so discarded this upload's
//     blocks (400 InvalidBlockList): depot.ErrExists if the blob exists.
//   - An earlier attempt of this request stored the blob, its response was
//     lost, and the retry found the name taken. Every commit carries the
//     MD5 of the blob (x-ms-blob-content-md5), so one HEAD tells: the same
//     MD5 means the blob is ours and PutNew succeeded.
//
// A different writer that stored the very same bytes in between looks the
// same as our own attempt; for locks that means the same content, which
// is why lock blobs should hold an owner id.
func (s *Store) commitError(ctx context.Context, name string, err error, exclusive bool, sum []byte) error {
	var se *Error
	if !errors.As(err, &se) {
		return fmt.Errorf("azblob: put %q: %w", name, err)
	}
	invalidList := se.Code == "InvalidBlockList"
	if !exclusive {
		if invalidList {
			return fmt.Errorf("azblob: put %q: another write or delete of the name finished during the upload and discarded its blocks: %w", name, err)
		}
		return fmt.Errorf("azblob: put %q: %w", name, err)
	}
	if !isExists(err) && !invalidList {
		return fmt.Errorf("azblob: put %q: %w", name, err)
	}
	if !se.retried && !invalidList {
		return fmt.Errorf("azblob: %q: %w", name, depot.ErrExists)
	}
	got, serr := s.contentMD5(ctx, name)
	switch {
	case serr == nil && se.retried && got == base64.StdEncoding.EncodeToString(sum):
		return nil
	case serr == nil:
		return fmt.Errorf("azblob: %q: %w", name, depot.ErrExists)
	case errors.Is(serr, depot.ErrNotFound):
		return fmt.Errorf("azblob: put %q: %w", name, err)
	}
	return fmt.Errorf("azblob: put %q: a refused commit (%v) could not be checked: %w", name, err, serr)
}

// contentMD5 returns the Content-MD5 property of the blob.
func (s *Store) contentMD5(ctx context.Context, name string) (string, error) {
	resp, err := s.do(ctx, request{method: "HEAD", blob: s.prefix + name})
	if err != nil {
		return "", blobError("stat", name, err)
	}
	resp.Body.Close()
	return resp.Header.Get("Content-Md5"), nil
}

// isExists reports whether err is the answer to If-None-Match: * on a
// taken name: 409 BlobAlreadyExists, or 412 ConditionNotMet.
func isExists(err error) bool {
	var se *Error
	return errors.As(err, &se) &&
		(se.StatusCode == http.StatusConflict && se.Code == "BlobAlreadyExists" ||
			se.StatusCode == http.StatusPreconditionFailed)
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
		return nil, fmt.Errorf("azblob: negative offset %d", offset)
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
		h.Set("X-Ms-Range", rng)
	}
	resp, err := s.do(ctx, request{method: "GET", blob: s.prefix + name, header: h, stream: true})
	if err != nil {
		var se *Error
		if errors.As(err, &se) && se.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			return blobio.Empty(), nil // offset at or past the end
		}
		return nil, blobError("get", name, err)
	}
	var body io.Reader = resp.Body
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if start, ok := contentRangeStart(resp.Header.Get("Content-Range")); !ok || start != offset {
			resp.Body.Close()
			return nil, fmt.Errorf("azblob: get %q: unexpected Content-Range %q", name, resp.Header.Get("Content-Range"))
		}
	case http.StatusOK:
		// The service ignored the range: skip to it here.
		if offset > 0 {
			if _, err := io.CopyN(io.Discard, body, offset); err != nil {
				resp.Body.Close()
				if err == io.EOF {
					return blobio.Empty(), nil
				}
				return nil, fmt.Errorf("azblob: get %q: %w", name, err)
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
	resp, err := s.do(ctx, request{method: "HEAD", blob: s.prefix + name})
	if err != nil {
		return depot.Info{}, blobError("stat", name, err)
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
		if meta, ok := strings.CutPrefix(strings.ToLower(k), "x-ms-meta-"); ok && meta != "" && len(vs) > 0 {
			if info.Metadata == nil {
				info.Metadata = map[string]string{}
			}
			info.Metadata[metaKey(meta)] = vs[0]
		}
	}
	return info, nil
}

// Delete implements depot.Store.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	resp, err := s.do(ctx, request{method: "DELETE", blob: s.prefix + name})
	if err != nil {
		if errors.Is(blobError("", name, err), depot.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("azblob: delete %q: %w", name, err)
	}
	resp.Body.Close()
	return nil
}

// PresignGet implements depot.Presigner. It needs a SharedKey.
func (s *Store) PresignGet(ctx context.Context, name string, expires time.Duration) (string, error) {
	if err := s.checkPresign(ctx, name, expires); err != nil {
		return "", err
	}
	return s.presign(name, "r", expires), nil
}

// PresignPut implements depot.Presigner. It needs a SharedKey. Besides
// Content-Type, the uploader must send the header
// "x-ms-blob-type: BlockBlob", which Azure requires on every upload. The
// URL does not bind the Content-Type: Azure keeps what the uploader sends.
func (s *Store) PresignPut(ctx context.Context, name string, expires time.Duration, opts *depot.PutOptions) (string, error) {
	if err := s.checkPresign(ctx, name, expires); err != nil {
		return "", err
	}
	if err := depot.CheckPutOptions(opts); err != nil {
		return "", err
	}
	if opts != nil && len(opts.Metadata) > 0 {
		return "", fmt.Errorf("%w: metadata is not supported in presigned uploads", depot.ErrInvalidOptions)
	}
	return s.presign(name, "cw", expires), nil
}

func (s *Store) presign(name, permissions string, expires time.Duration) string {
	protocol := "https"
	if s.base.Scheme == "http" {
		protocol = "https,http" // a local emulator
	}
	q := s.key.serviceSAS(sas{
		permissions: permissions,
		// Whole seconds, rounded up, so the URL is valid for at least
		// expires.
		expiry:   s.now().Add(expires + time.Second - 1).Truncate(time.Second),
		resource: "b",
		path:     s.container + "/" + s.prefix + name,
		protocol: protocol,
	})
	u := s.url(s.prefix+name, nil)
	u.RawQuery = q.Encode()
	return u.String()
}

// maxPresign is the longest validity depot allows, the same on every
// backend.
const maxPresign = 7 * 24 * time.Hour

func (s *Store) checkPresign(ctx context.Context, name string, expires time.Duration) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	if s.key == nil {
		return errors.New("azblob: presigned URLs need a SharedKey")
	}
	if expires < time.Second || expires > maxPresign {
		return fmt.Errorf("azblob: presigned URLs must be valid for 1 second to 7 days, not %v", expires)
	}
	return nil
}

func check(ctx context.Context, name string) error {
	if err := depot.ValidName(name); err != nil {
		return err
	}
	return ctx.Err()
}

// blobError maps a missing blob to depot.ErrNotFound. A missing container
// stays an *Error (ContainerNotFound).
func blobError(op, name string, err error) error {
	var se *Error
	if errors.As(err, &se) && se.StatusCode == http.StatusNotFound &&
		(se.Code == "" || se.Code == "BlobNotFound") {
		return fmt.Errorf("azblob: %q: %w", name, depot.ErrNotFound)
	}
	return fmt.Errorf("azblob: %s %q: %w", op, name, err)
}
