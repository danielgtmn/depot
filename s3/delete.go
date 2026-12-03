package s3

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ownlabs-dev/depot"
)

// maxDeleteBatch is the most keys S3's DeleteObjects takes per request.
const maxDeleteBatch = 1000

// DeleteFailure is a blob that DeleteMany could not delete, with the
// service's error code and message.
type DeleteFailure struct {
	Name    string
	Code    string // such as "AccessDenied"
	Message string
}

// DeleteError is returned by DeleteMany when the service refused to delete
// some of the blobs; the others are deleted. Deleting the failed names
// again is safe.
type DeleteError struct {
	Failed []DeleteFailure
}

func (e *DeleteError) Error() string {
	const show = 10
	var b strings.Builder
	fmt.Fprintf(&b, "s3: could not delete %d blobs: ", len(e.Failed))
	for i, f := range e.Failed[:min(len(e.Failed), show)] {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q (%s", f.Name, f.Code)
		if f.Message != "" {
			b.WriteString(": " + f.Message)
		}
		b.WriteString(")")
	}
	if len(e.Failed) > show {
		fmt.Fprintf(&b, " and %d more", len(e.Failed)-show)
	}
	return b.String()
}

// DeleteMany implements depot.BatchDeleter with DeleteObjects, up to 1000
// names per request. Names the service refused to delete are reported as
// *DeleteError; a failed request stops DeleteMany with its error.
func (s *Store) DeleteMany(ctx context.Context, names []string) error {
	for _, name := range names {
		if err := depot.ValidName(name); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Duplicates in one request are pointless at best.
	seen := make(map[string]bool, len(names))
	unique := make([]string, 0, len(names))
	for _, name := range names {
		if !seen[name] {
			seen[name] = true
			unique = append(unique, name)
		}
	}
	var failed []DeleteFailure
	for batch := range slices.Chunk(unique, maxDeleteBatch) {
		f, err := s.deleteBatch(ctx, batch)
		if err != nil {
			return err
		}
		failed = append(failed, f...)
	}
	if len(failed) > 0 {
		return &DeleteError{Failed: failed}
	}
	return nil
}

func (s *Store) deleteBatch(ctx context.Context, names []string) ([]DeleteFailure, error) {
	type object struct {
		Key string
	}
	var doc struct {
		XMLName xml.Name `xml:"Delete"`
		Quiet   bool
		Objects []object `xml:"Object"`
	}
	doc.Quiet = true // report only the failures
	for _, name := range names {
		doc.Objects = append(doc.Objects, object{s.prefix + name})
	}
	body, err := xml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	sum := md5.Sum(body)
	h := http.Header{
		"Content-Type": {"application/xml"},
		// DeleteObjects requires Content-MD5 (or a checksum header).
		"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])},
	}
	resp, err := s.do(ctx, request{method: "POST", key: "", query: url.Values{"delete": {""}}, header: h, body: body})
	if err != nil {
		return nil, fmt.Errorf("s3: delete %d blobs: %w", len(names), err)
	}
	var result struct {
		Errors []struct {
			Key     string
			Code    string
			Message string
		} `xml:"Error"`
	}
	if err := readXML(resp, &result); err != nil {
		return nil, fmt.Errorf("s3: delete %d blobs: %w", len(names), err)
	}
	var failed []DeleteFailure
	for _, e := range result.Errors {
		if e.Code == "NoSuchKey" {
			continue // missing names are not an error
		}
		name, _ := strings.CutPrefix(e.Key, s.prefix)
		failed = append(failed, DeleteFailure{Name: name, Code: e.Code, Message: e.Message})
	}
	return failed, nil
}
