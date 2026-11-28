package s3

import (
	"context"
	"crypto/md5"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/depot"
)

// multipart uploads first and the rest of r as a multipart upload. Nothing
// is visible until CompleteMultipartUpload succeeds; on any failure the
// upload is aborted, so the parts do not linger (and cost).
func (s *Store) multipart(ctx context.Context, name string, first []byte, r io.Reader, opts *depot.PutOptions, exclusive bool) (err error) {
	key := s.prefix + name
	h := http.Header{}
	putHeaders(h, opts, false)
	resp, err := s.do(ctx, request{method: "POST", key: key, query: url.Values{"uploads": {""}}, header: h, body: []byte{}})
	if err != nil {
		return fmt.Errorf("s3: put %q: start multipart upload: %w", name, err)
	}
	var created struct{ UploadId string }
	if err := readXML(resp, &created); err != nil {
		return fmt.Errorf("s3: put %q: start multipart upload: %w", name, err)
	}
	if created.UploadId == "" {
		return fmt.Errorf("s3: put %q: start multipart upload: no upload id", name)
	}
	uploadID := created.UploadId
	defer func() {
		if err != nil {
			s.abort(ctx, key, uploadID)
		}
	}()

	type part struct {
		Number int    `xml:"PartNumber"`
		ETag   string `xml:"ETag"`
	}
	var parts []part
	var sums [][md5.Size]byte // for confirmPut
	buf := first
	for n := 1; ; n++ {
		if n > maxParts {
			return fmt.Errorf("s3: put %q: more than %d parts of %d bytes; pass the size to Put or raise PartSize", name, maxParts, len(first))
		}
		etag, err := s.uploadPart(ctx, key, uploadID, n, buf)
		if err != nil {
			return fmt.Errorf("s3: put %q: part %d: %w", name, n, err)
		}
		parts = append(parts, part{n, etag})
		sums = append(sums, md5.Sum(buf))
		if len(buf) < len(first) {
			break // a short part is the last
		}
		buf = buf[:cap(buf)]
		m, rerr := io.ReadFull(r, buf)
		buf = buf[:m]
		if rerr == io.EOF {
			break
		}
		if rerr != nil && rerr != io.ErrUnexpectedEOF {
			return fmt.Errorf("s3: put %q: %w", name, rerr)
		}
	}

	var doc struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}
	doc.Parts = parts
	body, err := xml.Marshal(doc)
	if err != nil {
		return err
	}
	ch := http.Header{"Content-Type": {"application/xml"}}
	if exclusive {
		ch.Set("If-None-Match", "*")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err = s.do(ctx, request{method: "POST", key: key, query: url.Values{"uploadId": {uploadID}}, header: ch, body: body})
	if err != nil {
		// A retried Complete whose first attempt went through finds the
		// name taken (PutNew) or the upload gone (NoSuchUpload).
		status := 0
		if exclusive {
			status = http.StatusPreconditionFailed
		}
		if refusedAfterRetry(err, status, "NoSuchUpload") {
			return s.confirmPut(ctx, name, multipartETag(sums), err, exclusive)
		}
		return putError(name, err, exclusive)
	}
	var done struct{ ETag string }
	if err := readXML(resp, &done); err != nil {
		return putError(name, err, exclusive)
	}
	return nil
}

func (s *Store) uploadPart(ctx context.Context, key, uploadID string, n int, data []byte) (string, error) {
	q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {uploadID}}
	resp, err := s.do(ctx, request{method: "PUT", key: key, query: q, body: data})
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	etag := resp.Header.Get("ETag")
	if etag == "" {
		return "", errors.New("no ETag in response")
	}
	return etag, nil
}

// abort cancels a multipart upload, also when ctx was canceled.
func (s *Store) abort(ctx context.Context, key, uploadID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	resp, err := s.do(ctx, request{method: "DELETE", key: key, query: url.Values{"uploadId": {uploadID}}})
	if err == nil {
		resp.Body.Close()
	}
}

// List implements depot.Store.
func (s *Store) List(ctx context.Context, prefix string, fn func(depot.Info) error) error {
	if err := depot.ValidPrefix(prefix); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {s.prefix + prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := s.do(ctx, request{method: "GET", key: "", query: q})
		if err != nil {
			return fmt.Errorf("s3: list %q: %w", prefix, err)
		}
		var page struct {
			IsTruncated           bool
			NextContinuationToken string
			Contents              []struct {
				Key          string
				LastModified string
				ETag         string
				Size         int64
			}
		}
		if err := readXML(resp, &page); err != nil {
			return fmt.Errorf("s3: list %q: %w", prefix, err)
		}
		for _, c := range page.Contents {
			name, ok := strings.CutPrefix(c.Key, s.prefix)
			if !ok || !strings.HasPrefix(name, prefix) || depot.ValidName(name) != nil {
				continue // not a blob of this store
			}
			info := depot.Info{Name: name, Size: c.Size, ETag: strings.Trim(c.ETag, `"`)}
			if t, err := time.Parse(time.RFC3339Nano, c.LastModified); err == nil {
				info.ModTime = t
			}
			if err := fn(info); err != nil {
				return err
			}
		}
		if !page.IsTruncated {
			return nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == token {
			return fmt.Errorf("s3: list %q: truncated result without a new continuation token", prefix)
		}
		token = page.NextContinuationToken
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
