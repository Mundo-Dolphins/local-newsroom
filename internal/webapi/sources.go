package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// MaxSourceBodyBytes bounds the body of POST /api/v1/sources.
//
// It is far above MaxBodyBytes because the payload is article text, not a
// recipe input: the ordinary request body bound is sized for a few hundred
// bytes of JSON and would refuse the first article it was shown. It is still a
// bound, because a body of unbounded size is a memory problem the server cannot
// refuse politely.
//
// A corpus of tens of thousands of articles does not fit in one request. Send
// it in batches, or use `newsroom archive import` on the host; the bound makes
// that visible rather than letting one request take the process down.
const MaxSourceBodyBytes = 16 << 20 // 16 MiB

// SourceImportRequest is the body of POST /api/v1/sources.
//
// It carries the records plus the two things the payload cannot say about
// itself: which service supplied them, and whether the archive should write
// anything yet.
type SourceImportRequest struct {
	// Origin names the collecting service. It is recorded as the provenance of
	// every imported document.
	//
	// It is self-declared: the token identifies the caller, and the origin it
	// names is what the operator will read in the archive. A sender that lies
	// about its origin is a sender whose documents are traceable to the lie.
	Origin string `json:"origin,omitempty"`

	// Format is the shape of Records: "json", "ndjson" or "auto".
	Format string `json:"format,omitempty"`

	// Records is the batch, as raw JSON so the same parsing rules apply as on
	// the command line: an envelope, an array, a single record or NDJSON.
	Records json.RawMessage `json:"records"`

	// DryRun counts what would be imported without writing anything.
	DryRun bool `json:"dry_run,omitempty"`
}

// SourceImportResponse is the answer of POST /api/v1/sources.
type SourceImportResponse struct {
	// Origin is the origin service the material came from.
	Origin string `json:"origin,omitempty"`

	// DryRun reports that nothing was written.
	DryRun bool `json:"dry_run"`

	// Counts mirror the import result.
	Accepted  int `json:"accepted"`
	Imported  int `json:"imported"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped,omitempty"`

	// NotEmbedded counts documents archived but not vectorised.
	NotEmbedded int `json:"not_embedded,omitempty"`

	// Rejected is how many records were refused, and why.
	Rejected          int                 `json:"rejected"`
	Rejections        []RejectionResponse `json:"rejections,omitempty"`
	EmbeddingFailures []RejectionResponse `json:"embedding_failures,omitempty"`
}

// RejectionResponse is one refused record on the wire.
type RejectionResponse struct {
	Position int    `json:"position"`
	URL      string `json:"url,omitempty"`
	Code     string `json:"code"`
	Reason   string `json:"reason"`
}

// SourceImporter is the archive-import surface the source route calls.
//
// It is a narrow interface rather than the importer itself so the API layer
// does not need to know about chunkers, embedders or SQLite: it hands over a
// parsed batch and gets back what happened.
type SourceImporter interface {
	ImportSources(ctx context.Context, req SourceImportRequest) (SourceImportResponse, error)
}

// handleSourceImport imports material a collecting service sent.
//
// The route answers 200 rather than 202: an import is synchronous, and a
// collector that cannot see the per-record rejections cannot fix its corpus. A
// batch that was entirely refused still answers 200 with the reasons — the
// request was well formed; the records were not.
func (s *server) handleSourceImport(w http.ResponseWriter, r *http.Request) {
	if !s.withSources(w) {
		return
	}

	payload, err := readSourceBody(r)
	if err != nil {
		writeError(w, asBadRequest(err))
		return
	}

	var body SourceImportRequest
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&body); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, &apiError{
				status: http.StatusBadRequest,
				code:   codeBadRequest,
				err:    errors.New(`the request body must be a JSON object with a "records" field`),
			})
			return
		}
		writeError(w, asBadRequest(err))
		return
	}
	if dec.More() {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    errors.New("the request body must be a single JSON object"),
		})
		return
	}
	if !carriesRecords(body.Records) {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    errors.New(`the request carries no records: send {"origin":"…","records":[…]}`),
		})
		return
	}

	res, err := s.sources.ImportSources(r.Context(), body)
	if err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// carriesRecords reports whether a request actually carried records.
//
// An absent field, an empty array and an explicit null all mean the same thing:
// there is nothing to import. Refusing them is better than importing nothing and
// answering as though a batch had been received.
func carriesRecords(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	return string(trimmed) != "null"
}

// readSourceBody reads the request body up to the source bound.
//
// One byte past the limit is read so the excess is *seen*: a client is told
// how much was allowed rather than being shown a silently truncated batch, and
// half an imported corpus is worse than none.
func readSourceBody(r *http.Request) ([]byte, error) {
	defer func() { _ = r.Body.Close() }()
	buf, err := io.ReadAll(io.LimitReader(r.Body, MaxSourceBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading the request body: %w", err)
	}
	if len(buf) > MaxSourceBodyBytes {
		return nil, &apiError{
			status: http.StatusRequestEntityTooLarge,
			code:   codeTooLarge,
			err:    fmt.Errorf("the request body must be at most %d bytes; send the corpus in batches", MaxSourceBodyBytes),
		}
	}
	return buf, nil
}

// withSources reports whether this server can import, and answers 501 when it
// cannot.
func (s *server) withSources(w http.ResponseWriter) bool {
	if s.sources != nil {
		return true
	}
	writeError(w, &apiError{
		status: http.StatusNotImplemented,
		code:   codeNotAvailable,
		err:    errors.New("this server has no archive configured; import material with `newsroom archive import`"),
	})
	return false
}
