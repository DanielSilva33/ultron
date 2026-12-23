package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

var (
	// ErrOwnerCode: a code that is wrong, used or old. Which one is not said.
	ErrOwnerCode = errors.New("this code opens nothing: it is wrong, used or older than 5 minutes; run `ultron board open` again")
	// ErrOwnerTries: too many wrong codes, whoever sent them.
	ErrOwnerTries = errors.New("too many wrong codes: wait a minute")
)

const (
	ownerTries  = 10
	ownerWindow = time.Minute
	secretLen   = 43 // 32 bytes in base64url
	ownerPrefix = prefix + string(domain.ClassOwner) + "_"
)

// OwnerStore keeps hashes only.
type OwnerStore interface {
	SaveCode(ctx context.Context, hash string, at, expires time.Time) error
	// Trade uses an open code up and opens a session, or neither.
	Trade(ctx context.Context, code, session string, at, expires time.Time) (bool, error)
	// Session finds a live session and notes that it was seen.
	Session(ctx context.Context, hash string, at time.Time) (s domain.OwnerSession, ok bool, err error)
	End(ctx context.Context, hash string, at time.Time) error
	// EndAll ends every session and every code still open.
	EndAll(ctx context.Context, at time.Time) (sessions int, err error)
}

// Owner knows the owner's browsers: a code made with his operator token,
// traded once for a token that the page keeps.
type Owner struct {
	Store OwnerStore
	Now   func() time.Time // nil: time.Now

	mu    sync.Mutex
	wrong []time.Time
	ended chan struct{} // nil: nobody listens
}

func (o *Owner) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func secret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Code makes a code that is good once, until expires.
func (o *Owner) Code(ctx context.Context) (code string, expires time.Time, err error) {
	if code, err = secret(); err != nil {
		return "", expires, err
	}
	at := o.now()
	expires = at.Add(domain.OwnerCodeTTL)
	if err = o.Store.SaveCode(ctx, Hash(code), at, expires); err != nil {
		return "", expires, err
	}
	return code, expires, nil
}

// IsOwnerToken tells the form of an owner's token, not whether it holds.
func IsOwnerToken(token string) bool {
	return len(token) == len(ownerPrefix)+secretLen && strings.HasPrefix(token, ownerPrefix)
}

// Trade gives a browser its token for a code.
func (o *Owner) Trade(ctx context.Context, code string) (token string, until time.Time, err error) {
	at := o.now()
	if token, err = secret(); err != nil {
		return "", until, err
	}
	token, until = ownerPrefix+token, at.Add(domain.OwnerSessionTTL)
	ok := len(code) == secretLen
	if ok {
		if ok, err = o.Store.Trade(ctx, Hash(code), Hash(token), at, until); err != nil {
			return "", until, err
		}
	}
	if !ok {
		return "", until, o.isWrong(at)
	}
	return token, until, nil
}

// isWrong counts a wrong code and says what to answer. It never holds up a
// good one: 32 random bytes are not guessed, and any program here can send junk.
func (o *Owner) isWrong(at time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for len(o.wrong) > 0 && at.Sub(o.wrong[0]) >= ownerWindow {
		o.wrong = o.wrong[1:]
	}
	if len(o.wrong) >= ownerTries {
		return ErrOwnerTries
	}
	o.wrong = append(o.wrong, at)
	return ErrOwnerCode
}

func (o *Owner) Session(ctx context.Context, token string) (s domain.OwnerSession, ok bool, err error) {
	if !IsOwnerToken(token) {
		return s, false, nil
	}
	return o.Store.Session(ctx, Hash(token), o.now())
}

func (o *Owner) End(ctx context.Context, token string) error {
	if !IsOwnerToken(token) {
		return nil
	}
	defer o.tell()
	return o.Store.End(ctx, Hash(token), o.now())
}

func (o *Owner) EndAll(ctx context.Context) (int, error) {
	defer o.tell()
	return o.Store.EndAll(ctx, o.now())
}

// Ended is closed when a session ends next, whichever it is.
func (o *Owner) Ended() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ended == nil {
		o.ended = make(chan struct{})
	}
	return o.ended
}

func (o *Owner) tell() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ended != nil {
		close(o.ended)
		o.ended = nil
	}
}
