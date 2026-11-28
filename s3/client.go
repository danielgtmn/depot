package s3

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Error is a failed request: the HTTP status and, where the service sent
// one, its error code and message. Missing objects are reported as
// depot.ErrNotFound and taken names as depot.ErrExists instead.
type Error struct {
	StatusCode int
	Code       string // such as "AccessDenied" or "NoSuchBucket"; may be empty
	Message    string
	RequestID  string

	retryAfter time.Duration
	// retried is set when an earlier attempt of the same request failed
	// in a way that leaves open whether the service carried it out (a
	// network error or a server error), so this response may answer a
	// request that already succeeded.
	retried bool
}

func (e *Error) Error() string {
	msg := strconv.Itoa(e.StatusCode) + " " + http.StatusText(e.StatusCode)
	if e.Code != "" {
		msg += ": " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.RequestID != "" {
		msg += " (request id " + e.RequestID + ")"
	}
	return msg
}

// request is one S3 call. body is sent as is (and resent on retries);
// stream leaves the response body open for the caller.
type request struct {
	method string
	key    string // already prefixed; "" for the bucket
	query  url.Values
	header http.Header
	body   []byte
	stream bool
}

// Response bodies read into memory (errors, XML results) are limited to
// this size; a list page of 1000 long keys is well below.
const maxResponseBody = 16 << 20

// do sends the request, retrying server errors, throttling and network
// errors with exponential backoff, and returns a 2xx response. The caller
// closes its body. Other statuses become *Error.
func (s *Store) do(ctx context.Context, r request) (*http.Response, error) {
	var lastErr error
	for attempt := range s.attempts {
		if attempt > 0 {
			if err := s.sleep(ctx, backoff(attempt, lastErr)); err != nil {
				return nil, err
			}
		}
		resp, err := s.send(ctx, r)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue // network error
		}
		if resp.StatusCode/100 == 2 {
			return resp, nil
		}
		serr := readError(resp)
		serr.retried = attempt > 0
		if !retryable(serr) {
			return nil, serr
		}
		lastErr = serr
	}
	return nil, fmt.Errorf("after %d attempts: %w", s.attempts, lastErr)
}

func (s *Store) send(ctx context.Context, r request) (*http.Response, error) {
	u := s.objectURL(r.key, r.query)
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header = cloneHeader(r.header)
	if r.body != nil {
		req.ContentLength = int64(len(r.body))
	} else if r.method == "PUT" || r.method == "POST" {
		req.ContentLength = 0
		req.Body = http.NoBody
	}
	hash := emptySHA256
	if len(r.body) > 0 {
		hash = payloadHash(r.body)
	}
	req.Header.Set("X-Amz-Content-Sha256", hash)
	// Ask for the bytes as stored: no transparent decompression.
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "depot")
	s.signer.sign(req, hash, s.now())
	return s.client.Do(req)
}

// readError reads an S3 error response into *Error.
func readError(resp *http.Response) *Error {
	defer resp.Body.Close()
	e := &Error{StatusCode: resp.StatusCode, RequestID: resp.Header.Get("X-Amz-Request-Id")}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var x struct {
		Code      string
		Message   string
		RequestID string `xml:"RequestId"`
	}
	if xml.Unmarshal(data, &x) == nil {
		e.Code, e.Message = x.Code, x.Message
		if x.RequestID != "" {
			e.RequestID = x.RequestID
		}
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
			e.retryAfter = time.Duration(min(secs, 60)) * time.Second
		}
	}
	return e
}

// retryable reports whether a failed request may succeed when sent again.
func retryable(e *Error) bool {
	switch e.StatusCode {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout, http.StatusTooManyRequests:
		return true
	case http.StatusConflict:
		// Concurrent conditional writes to one key; AWS asks to retry.
		return e.Code == "ConditionalRequestConflict" || e.Code == "OperationAborted"
	case http.StatusBadRequest, http.StatusForbidden:
		return e.Code == "RequestTimeout" || e.Code == "SlowDown" || e.Code == "Throttling" ||
			e.Code == "ThrottlingException"
	}
	return e.Code == "SlowDown" || e.Code == "InternalError"
}

// backoff is the wait before attempt (1-based): exponential from 200ms with
// full jitter, at most 10s, or what the service asked for in Retry-After.
func backoff(attempt int, lastErr error) time.Duration {
	var se *Error
	if errors.As(lastErr, &se) && se.retryAfter > 0 {
		return se.retryAfter
	}
	d := min(200*time.Millisecond<<min(attempt-1, 10), 10*time.Second)
	return d/2 + rand.N(d/2+1)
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

// readXML reads a 2xx response body into v, with a size limit. An <Error>
// document (which CompleteMultipartUpload may send with status 200) becomes
// *Error.
func readXML(resp *http.Response, v any) error {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponseBody {
		return errors.New("response too large")
	}
	var root struct{ XMLName xml.Name }
	if err := xml.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	if root.XMLName.Local == "Error" {
		e := &Error{StatusCode: resp.StatusCode}
		var x struct{ Code, Message, RequestId string }
		xml.Unmarshal(data, &x)
		e.Code, e.Message, e.RequestID = x.Code, x.Message, x.RequestId
		return e
	}
	if err := xml.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	return nil
}
