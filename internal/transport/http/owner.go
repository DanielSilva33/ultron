package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// OwnerService knows which browsers are the owner's.
type OwnerService interface {
	Code(ctx context.Context) (code string, expires time.Time, err error)
	Trade(ctx context.Context, code string) (token string, until time.Time, err error)
	Session(ctx context.Context, token string) (s domain.OwnerSession, ok bool, err error)
	End(ctx context.Context, token string) error
	EndAll(ctx context.Context) (int, error)
	// Ended is closed when a session ends next, whichever it is.
	Ended() <-chan struct{}
}

type ownerKey struct{}

// ownerWatch lets a request that stays open see its session end.
type ownerWatch struct {
	svc   OwnerService
	token string
	ended <-chan struct{} // taken before the session was last found live
}

// live asks again. A session that cannot be read counts as over: the page
// connects again.
func (o *ownerWatch) live(ctx context.Context) bool {
	o.ended = o.svc.Ended()
	_, ok, err := o.svc.Session(ctx, o.token)
	return ok && err == nil
}

// ownerRoutes: the page's three on mux, before any authentication, since
// one without a token asks them too; the operator's two on v1.
func ownerRoutes(mux, v1 *http.ServeMux, svc OwnerService) {
	fail := func(w http.ResponseWriter, r *http.Request, err error) {
		Add(r.Context(), "owner_error", err.Error())
		writeError(w, r, http.StatusInternalServerError, "internal", "the owner's session failed")
	}
	mux.Handle("POST "+api.OwnerSessionPath, fromClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.OwnerTrade
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		token, until, err := svc.Trade(r.Context(), req.Code)
		switch {
		case errors.Is(err, auth.ErrOwnerTries):
			w.Header().Set("Retry-After", "60")
			writeError(w, r, http.StatusTooManyRequests, domain.ReasonRateLimited, err.Error())
			return
		case errors.Is(err, auth.ErrOwnerCode):
			writeError(w, r, http.StatusUnauthorized, "owner_code", err.Error())
			return
		case err != nil:
			fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, api.OwnerToken{Token: token, Until: until.UTC()})
	})))
	mux.Handle("GET "+api.OwnerSessionPath, fromClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok, err := svc.Session(r.Context(), bearer(r))
		if err != nil {
			fail(w, r, err)
			return
		}
		st := api.OwnerState{Owner: ok}
		if ok {
			since, until := s.Since.UTC(), s.Until.UTC()
			st.Since, st.Until = &since, &until
		}
		writeJSON(w, http.StatusOK, st)
	})))
	mux.Handle("DELETE "+api.OwnerSessionPath, fromClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := svc.End(r.Context(), bearer(r)); err != nil {
			fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))

	v1.Handle("POST "+api.OwnerCodesPath, require(domain.CapCurate, func(w http.ResponseWriter, r *http.Request) {
		code, expires, err := svc.Code(r.Context())
		if err != nil {
			fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, api.OwnerCode{Code: code, ExpiresAt: expires})
	}))
	v1.Handle("DELETE "+api.OwnerSessionsPath, require(domain.CapCurate, func(w http.ResponseWriter, r *http.Request) {
		n, err := svc.EndAll(r.Context())
		if err != nil {
			fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, api.OwnerClosed{Ended: n})
	}))
}
