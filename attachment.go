package tracova

import (
	"bytes"
	"context"
	"net/http"
	"slices"
)

const (
	// maxAttachmentBytes is the server's limit for one.
	maxAttachmentBytes = 640 << 10
	// maxEnvelopeBytes keeps an event and its attachments under the
	// server's 1 MiB, also when gzip gains nothing.
	maxEnvelopeBytes = 1000 << 10
)

// Attachment is a file sent with an event.
type Attachment struct {
	Name string
	// ContentType defaults to what Data looks like. Images, text and JSON
	// open in Tracova; anything else is stored as plain bytes.
	ContentType string
	// Data is at most 640 KiB. In JSON the server filters secret keys; every
	// other content is stored as it is.
	Data []byte
}

// Attach sends a file with every later event of ctx, e.g. the document that
// could not be read. An attachment of the same name is replaced. All files
// of one event together have about 500 KiB to 1 MiB of room; what does not
// fit is left out, never the event.
func Attach(ctx context.Context, a Attachment) {
	a.Data = bytes.Clone(a.Data) // the caller may reuse its buffer
	s := scopeOf(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.attachments, func(b Attachment) bool { return b.Name == a.Name }); i >= 0 {
		s.attachments[i] = a
		return
	}
	s.attachments = append(s.attachments, a)
}

// fitting returns the attachments that can travel with an event of size bytes.
func (c *Client) fitting(in []Attachment, size int) []Attachment {
	var out []Attachment
	for _, a := range in {
		if len(a.Data) == 0 {
			continue
		}
		if len(a.Data) > maxAttachmentBytes || size+len(a.Data) > maxEnvelopeBytes {
			c.log.Printf("attachment %q of %d bytes left out: no room", a.Name, len(a.Data))
			continue
		}
		if a.ContentType == "" {
			a.ContentType = http.DetectContentType(a.Data)
		}
		size += len(a.Data)
		out = append(out, a)
	}
	return out
}
