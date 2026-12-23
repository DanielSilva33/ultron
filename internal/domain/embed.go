package domain

import (
	"errors"
	"fmt"
)

// EmbedDim is the dimension of the chosen embedder (ADR-0004).
const EmbedDim = 384

// Header variants: what an embedded passage carries before the body.
// HeaderFull is the stored-vector contract of ADR-0004; the others exist for
// the eval sweep.
const (
	HeaderFull    = "full"    // path · title · heading path · part
	HeaderTitle   = "title"   // title · heading path
	HeaderHeading = "heading" // heading path
	HeaderNone    = "none"    // body only
)

// ErrEmbedSpace: vectors of another model, variant or dimension are never
// compared; the vector leg refuses instead.
var ErrEmbedSpace = errors.New("embedding space mismatch")

// ErrEmbedRefused: the embedder refused one input; others may still pass.
var ErrEmbedRefused = errors.New("embedder: input refused")

// ErrIndexing: a question got no vector in its time while the index was being
// read by the same embedder, or a pass is filling a space that lacks much.
var ErrIndexing = errors.New("the embedder is reading the index")

// ErrChunkGone: a doc upsert deleted a chunk of the batch being stored.
var ErrChunkGone = errors.New("a chunk was deleted while its vector was stored")

// EmbedSpace is one set of comparable vectors: a model id (it carries the
// model file's hash, so a new file is a new space), the header variant of
// the embedded text and the dimension.
type EmbedSpace struct {
	Model  string
	Header string // "" is HeaderFull
	Dim    int
}

// Key is the chunk_embedding.model value of the space.
func (s EmbedSpace) Key() string {
	if s.Header == "" || s.Header == HeaderFull {
		return s.Model
	}
	return s.Model + "+" + s.Header
}

// Valid: a key that fits the column and a dimension pgvector's halfvec takes.
func (s EmbedSpace) Valid() error {
	switch s.Header {
	case "", HeaderFull, HeaderTitle, HeaderHeading, HeaderNone:
	default:
		return fmt.Errorf("%w: header variant %q", ErrEmbedSpace, s.Header)
	}
	if s.Model == "" || len(s.Key()) > 128 || s.Dim < 1 || s.Dim > 4000 {
		return fmt.Errorf("%w: model 1-128 bytes, dim 1-4000", ErrEmbedSpace)
	}
	return nil
}

// EmbedChunk is a stored piece waiting for its vector.
type EmbedChunk struct {
	ID                           int64
	Title, Heading, Header, Body string
}

// Text is what the model reads for the piece under a header variant.
func (c EmbedChunk) Text(header string) string {
	h := c.Header
	switch header {
	case HeaderNone:
		return c.Body
	case HeaderHeading:
		h = c.Heading
	case HeaderTitle:
		h = c.Title
		if c.Heading != "" {
			h += " · " + c.Heading
		}
	}
	if h == "" {
		return c.Body
	}
	return h + "\n" + c.Body
}

type ChunkVector struct {
	ChunkID int64
	V       []float32
}

// VectorQuery is exact KNN in one space: one hit per section, by its
// nearest piece. Scopes, Shared, Superseded and Roots read as in LexicalQuery.
type VectorQuery struct {
	Space              EmbedSpace
	Vec                []float32
	Scopes             []string
	Shared, Superseded bool
	Roots              DocRoots
	Limit              int
}
