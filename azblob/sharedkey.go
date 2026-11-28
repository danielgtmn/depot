package azblob

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// sharedKey signs requests with an account key, as described in
// "Authorize with Shared Key" (Blob service, version 2009-09-19 and later),
// and makes service SAS tokens ("Create a service SAS", version 2020-12-06
// and later).
type sharedKey struct {
	account string
	key     []byte // the decoded account key
}

// sign sets x-ms-date and the Authorization header. The request must have
// every other header already set.
func (k *sharedKey) sign(req *http.Request, now time.Time) {
	req.Header.Set("X-Ms-Date", now.UTC().Format(http.TimeFormat))
	sig := k.hmac(k.stringToSign(req))
	req.Header.Set("Authorization", "SharedKey "+k.account+":"+sig)
}

func (k *sharedKey) hmac(s string) string {
	m := hmac.New(sha256.New, k.key)
	m.Write([]byte(s))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// stringToSign builds the Shared Key string-to-sign of req.
func (k *sharedKey) stringToSign(req *http.Request) string {
	h := req.Header
	length := ""
	if req.ContentLength > 0 {
		// Empty for zero since version 2015-02-21.
		length = strconv.FormatInt(req.ContentLength, 10)
	}
	var b strings.Builder
	for _, v := range []string{
		req.Method,
		h.Get("Content-Encoding"),
		h.Get("Content-Language"),
		length,
		h.Get("Content-Md5"),
		h.Get("Content-Type"),
		"", // Date: x-ms-date is signed instead
		h.Get("If-Modified-Since"),
		h.Get("If-Match"),
		h.Get("If-None-Match"),
		h.Get("If-Unmodified-Since"),
		h.Get("Range"),
	} {
		b.WriteString(v)
		b.WriteByte('\n')
	}
	b.WriteString(canonicalHeaders(h))
	b.WriteString(canonicalResource(k.account, req.URL))
	return b.String()
}

// canonicalHeaders lists the x-ms-* headers in lower case, sorted with
// headerCompare, one "name:value\n" each, with the values trimmed like the
// Azure SDKs do.
func canonicalHeaders(h http.Header) string {
	var names []string
	for name := range h {
		if l := strings.ToLower(name); strings.HasPrefix(l, "x-ms-") {
			names = append(names, l)
		}
	}
	slices.SortFunc(names, headerCompare)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(strings.TrimSpace(strings.Join(h.Values(name), ",")))
		b.WriteByte('\n')
	}
	return b.String()
}

// headerCompare orders header names the way the service does, which is
// not byte order: the service compares like Windows' culture-aware string
// comparison, which skips '-' and puts '_' before digits and letters. The
// Azure SDKs (and Azurite) do the same. This covers the characters of the
// headers depot sends (a-z, 0-9, '-' and the '_' of metadata names);
// names that are equal without their '-' fall back to byte order.
func headerCompare(a, b string) int {
	i, j := 0, 0
	for {
		for i < len(a) && a[i] == '-' {
			i++
		}
		for j < len(b) && b[j] == '-' {
			j++
		}
		switch {
		case i == len(a) && j == len(b):
			return strings.Compare(a, b)
		case i == len(a):
			return -1
		case j == len(b):
			return 1
		}
		if wa, wb := headerWeight(a[i]), headerWeight(b[j]); wa != wb {
			if wa < wb {
				return -1
			}
			return 1
		}
		i++
		j++
	}
}

func headerWeight(c byte) int {
	if c == '_' {
		return -1 // before '0'
	}
	return int(c)
}

// canonicalResource is "/account/path" and then each query parameter as
// "\nname:value", names in lower case and sorted, several values sorted
// and joined with ','. The path is used as encoded in the URL; with an
// emulator such as Azurite it starts with the account again.
func canonicalResource(account string, u *url.URL) string {
	var b strings.Builder
	b.WriteString("/")
	b.WriteString(account)
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	b.WriteString(path)
	q := map[string][]string{}
	for name, vs := range u.Query() {
		l := strings.ToLower(name)
		q[l] = append(q[l], vs...)
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range q {
			if !yield(name) {
				return
			}
		}
	})
	for _, name := range names {
		vs := slices.Clone(q[name])
		slices.Sort(vs)
		b.WriteString("\n")
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(strings.Join(vs, ","))
	}
	return b.String()
}

// sas holds the fields of a service SAS that depot uses.
type sas struct {
	permissions string // in the order racwdl
	expiry      time.Time
	resource    string // "b" for a blob, "c" for a container
	path        string // "container" or "container/blob", unescaped
	protocol    string // "https" or "https,http"
}

// serviceSAS returns the query string of a service SAS.
func (k *sharedKey) serviceSAS(s sas) url.Values {
	expiry := s.expiry.UTC().Format(sasTime)
	sig := k.hmac(k.sasStringToSign(s, expiry))
	return url.Values{
		"sv":  {APIVersion},
		"sr":  {s.resource},
		"sp":  {s.permissions},
		"se":  {expiry},
		"spr": {s.protocol},
		"sig": {sig},
	}
}

const sasTime = "2006-01-02T15:04:05Z"

// sasStringToSign is the string-to-sign of a service SAS for the Blob
// service, version 2020-12-06 and later. Fields depot does not use
// (start, identifier, IP, snapshot, encryption scope, response headers)
// are empty.
func (k *sharedKey) sasStringToSign(s sas, expiry string) string {
	return strings.Join([]string{
		s.permissions,
		"", // signedStart: valid from now
		expiry,
		"/blob/" + k.account + "/" + s.path,
		"", // signedIdentifier
		"", // signedIP
		s.protocol,
		APIVersion,
		s.resource,
		"",                 // signedSnapshotTime
		"",                 // signedEncryptionScope
		"", "", "", "", "", // rscc, rscd, rsce, rscl, rsct
	}, "\n")
}
