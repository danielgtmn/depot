package azblob

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ownlabs-dev/depot"
)

// putBlocks uploads first and the rest of r as blocks, then commits them
// with Put Block List. Nothing is visible until the commit succeeds.
//
// Block ids have one length (Azure requires that within a blob) and start
// with a random id of this upload, so concurrent uploads to one name do
// not mix their blocks.
func (s *Store) putBlocks(ctx context.Context, name string, first []byte, r io.Reader, opts *depot.PutOptions, exclusive bool) error {
	blob := s.prefix + name
	var upload [12]byte
	rand.Read(upload[:])
	uploadID := hex.EncodeToString(upload[:])

	var ids []string
	sum := md5.New()
	buf := first
	for n := 0; ; n++ {
		if n >= maxBlocks {
			return fmt.Errorf("azblob: put %q: more than %d blocks of %d bytes; pass the size to Put or raise BlockSize", name, maxBlocks, len(first))
		}
		id := base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "%s-%05d", uploadID, n))
		if err := s.putBlock(ctx, blob, id, buf); err != nil {
			return fmt.Errorf("azblob: put %q: block %d: %w", name, n, err)
		}
		ids = append(ids, id)
		sum.Write(buf)
		if len(buf) < len(first) {
			break // a short block is the last
		}
		buf = buf[:cap(buf)]
		m, rerr := io.ReadFull(r, buf)
		buf = buf[:m]
		if rerr == io.EOF {
			break
		}
		if rerr != nil && rerr != io.ErrUnexpectedEOF {
			return fmt.Errorf("azblob: put %q: %w", name, rerr)
		}
	}

	var doc struct {
		XMLName xml.Name `xml:"BlockList"`
		Latest  []string `xml:"Latest"`
	}
	doc.Latest = ids
	body, err := xml.Marshal(doc)
	if err != nil {
		return err
	}
	body = append([]byte(xml.Header), body...)
	h := http.Header{"Content-Type": {"application/xml"}}
	putHeaders(h, opts, exclusive, sum.Sum(nil))
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := s.do(ctx, request{method: "PUT", blob: blob, query: url.Values{"comp": {"blocklist"}}, header: h, body: body})
	if err != nil {
		return s.commitError(ctx, name, err, exclusive, sum.Sum(nil))
	}
	resp.Body.Close()
	return nil
}

func (s *Store) putBlock(ctx context.Context, blob, id string, data []byte) error {
	q := url.Values{"comp": {"block"}, "blockid": {id}}
	resp, err := s.do(ctx, request{method: "PUT", blob: blob, query: q, body: data})
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// listPage is the part of a List Blobs response that List reads.
type listPage struct {
	Blobs struct {
		Blob []struct {
			Name struct {
				Encoded bool   `xml:"Encoded,attr"`
				Value   string `xml:",chardata"`
			}
			Properties struct {
				LastModified  string `xml:"Last-Modified"`
				ContentLength int64  `xml:"Content-Length"`
				Etag          string
			}
		}
	}
	NextMarker string
}

// List implements depot.Store.
func (s *Store) List(ctx context.Context, prefix string, fn func(depot.Info) error) error {
	if err := depot.ValidPrefix(prefix); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	marker := ""
	for {
		q := url.Values{
			"restype":    {"container"},
			"comp":       {"list"},
			"prefix":     {s.prefix + prefix},
			"maxresults": {strconv.Itoa(s.pageSize)},
		}
		if marker != "" {
			q.Set("marker", marker)
		}
		resp, err := s.do(ctx, request{method: "GET", query: q})
		if err != nil {
			return fmt.Errorf("azblob: list %q: %w", prefix, err)
		}
		var page listPage
		if err := readXML(resp, &page); err != nil {
			return fmt.Errorf("azblob: list %q: %w", prefix, err)
		}
		for _, b := range page.Blobs.Blob {
			full := b.Name.Value
			if b.Name.Encoded {
				if full, err = url.PathUnescape(full); err != nil {
					continue
				}
			}
			name, ok := strings.CutPrefix(full, s.prefix)
			if !ok || !strings.HasPrefix(name, prefix) || depot.ValidName(name) != nil {
				continue // not a blob of this store
			}
			info := depot.Info{Name: name, Size: b.Properties.ContentLength, ETag: strings.Trim(b.Properties.Etag, `"`)}
			if t, err := http.ParseTime(b.Properties.LastModified); err == nil {
				info.ModTime = t
			}
			if err := fn(info); err != nil {
				return err
			}
		}
		if page.NextMarker == "" {
			return nil
		}
		if page.NextMarker == marker {
			return fmt.Errorf("azblob: list %q: the same continuation marker twice", prefix)
		}
		marker = page.NextMarker
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
