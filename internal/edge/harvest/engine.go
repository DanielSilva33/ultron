package harvest

import (
	"context"
	"errors"
)

// Extractor answers a prompt with one JSON document in the shape of schema.
// It gets no tools and no session: the prompt is all it sees.
//
// ErrAnswer means this prompt got no usable answer (asked once more, then
// given up). Any other error means the engine is not there: the pass stops
// and the same turns are read again on the next one.
type Extractor interface {
	Extract(ctx context.Context, prompt string, schema []byte) (answer []byte, err error)
}

var (
	ErrAnswer   = errors.New("harvest: the answer does not fit the schema")
	ErrNoEngine = errors.New("harvest: no engine")
)
