package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// AWS Signature Version 4, as described in
// https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html
// and pinned by AWS's published examples in sigv4_test.go.

const (
	sigAlgorithm    = "AWS4-HMAC-SHA256"
	amzDateFormat   = "20060102T150405Z"
	emptySHA256     = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedPayload = "UNSIGNED-PAYLOAD"
)

type signer struct {
	accessKey    string
	secretKey    string
	sessionToken string
	region       string
	service      string
}

// unsignedHeaders are left out of the signature: proxies and the HTTP
// client may change them.
var unsignedHeaders = map[string]bool{
	"user-agent":      true,
	"accept-encoding": true,
	"authorization":   true,
	"content-length":  true,
	"expect":          true,
	"connection":      true,
}

// sign adds X-Amz-Date (and X-Amz-Security-Token) and the Authorization
// header to req. Every header already set on req, except unsignedHeaders,
// is signed, plus Host. payloadHash is the hex SHA-256 of the body or
// unsignedPayload; it is not added as a header here (S3 needs
// X-Amz-Content-Sha256, which the caller sets).
func (s *signer) sign(req *http.Request, payloadHash string, now time.Time) {
	now = now.UTC()
	amzDate := now.Format(amzDateFormat)
	req.Header.Set("X-Amz-Date", amzDate)
	if s.sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.sessionToken)
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	canonHeaders, signedHeaders := canonicalHeaders(req.Header, host)
	creq := strings.Join([]string{
		req.Method,
		canonicalURI(req.URL),
		canonicalQuery(req.URL.Query()),
		canonHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")
	scope := s.scope(now)
	sig := s.signature(now, stringToSign(amzDate, scope, creq))
	req.Header.Set("Authorization", sigAlgorithm+" Credential="+s.accessKey+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+sig)
}

// presign returns u with the query parameters of a presigned request for
// method, valid for expires from now. header holds extra headers the
// client must send (such as Content-Type); Host is always signed.
func (s *signer) presign(method string, u *url.URL, header http.Header, expires time.Duration, now time.Time) *url.URL {
	now = now.UTC()
	amzDate := now.Format(amzDateFormat)
	scope := s.scope(now)
	canonHeaders, signedHeaders := canonicalHeaders(header, u.Host)
	q := u.Query()
	q.Set("X-Amz-Algorithm", sigAlgorithm)
	q.Set("X-Amz-Credential", s.accessKey+"/"+scope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.FormatInt(int64(expires/time.Second), 10))
	q.Set("X-Amz-SignedHeaders", signedHeaders)
	if s.sessionToken != "" {
		q.Set("X-Amz-Security-Token", s.sessionToken)
	}
	creq := strings.Join([]string{
		method,
		canonicalURI(u),
		canonicalQuery(q),
		canonHeaders,
		signedHeaders,
		unsignedPayload,
	}, "\n")
	sig := s.signature(now, stringToSign(amzDate, scope, creq))
	out := *u
	out.RawQuery = canonicalQuery(q) + "&X-Amz-Signature=" + sig
	return &out
}

func (s *signer) scope(now time.Time) string {
	return now.Format("20060102") + "/" + s.region + "/" + s.service + "/aws4_request"
}

func (s *signer) signature(now time.Time, sts string) string {
	k := hmacSHA256([]byte("AWS4"+s.secretKey), now.Format("20060102"))
	k = hmacSHA256(k, s.region)
	k = hmacSHA256(k, s.service)
	k = hmacSHA256(k, "aws4_request")
	return hex.EncodeToString(hmacSHA256(k, sts))
}

func stringToSign(amzDate, scope, canonicalRequest string) string {
	h := sha256.Sum256([]byte(canonicalRequest))
	return sigAlgorithm + "\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// canonicalHeaders returns the canonical header block (each line
// "name:value\n") and the signed header list.
func canonicalHeaders(h http.Header, host string) (string, string) {
	vals := map[string]string{"host": host}
	for k, vs := range h {
		lk := strings.ToLower(k)
		if unsignedHeaders[lk] || lk == "host" {
			continue
		}
		trimmed := make([]string, len(vs))
		for i, v := range vs {
			trimmed[i] = strings.Join(strings.Fields(v), " ")
		}
		vals[lk] = strings.Join(trimmed, ",")
	}
	names := make([]string, 0, len(vals))
	for k := range vals {
		names = append(names, k)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(vals[k])
		b.WriteByte('\n')
	}
	return b.String(), strings.Join(names, ";")
}

// canonicalURI is the URI-encoded path. S3 encodes each segment once (no
// double encoding), keeping '/'.
func canonicalURI(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		return "/"
	}
	// Re-encode from the decoded path, so the result is the strict AWS
	// encoding whatever form the URL came in.
	dec, err := url.PathUnescape(p)
	if err != nil {
		dec = u.Path
	}
	return uriEncode(dec, false)
}

// canonicalQuery sorts the parameters by name, then value, and encodes
// both strictly.
func canonicalQuery(q url.Values) string {
	type kv struct{ k, v string }
	var pairs []kv
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, kv{uriEncode(k, true), uriEncode(v, true)})
		}
	}
	slices.SortFunc(pairs, func(a, b kv) int {
		if c := strings.Compare(a.k, b.k); c != 0 {
			return c
		}
		return strings.Compare(a.v, b.v)
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

// uriEncode encodes every byte except the unreserved characters
// A-Z a-z 0-9 - . _ ~ (and '/' unless encodeSlash), as AWS requires.
func uriEncode(s string, encodeSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			c == '-' || c == '.' || c == '_' || c == '~' || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}
