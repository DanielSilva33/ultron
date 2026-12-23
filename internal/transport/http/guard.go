package httpapi

import (
	"context"
	"mime"
	"net/http"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// ClientHeader must be present on every /v1 call. A browser cannot send it
// cross-origin without a preflight, which the brain never approves.
const ClientHeader = "X-Ultron-Client"

const maxBody = api.MaxRequestBody

// Authenticator maps a bearer token to its class.
type Authenticator interface {
	Authenticate(token string) (domain.Class, error)
}

// hostGuard blocks DNS rebinding (Host) and cross-site calls (Origin,
// Sec-Fetch-Site) on every route, the UI and /healthz included.
func hostGuard(hosts, origins []string, next http.Handler) http.Handler {
	hostSet := set(hosts)
	originSet := set(origins)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostSet[strings.ToLower(r.Host)] {
			writeError(w, r, http.StatusForbidden, "forbidden_host", "host not allowed")
			return
		}
		if o := r.Header.Get("Origin"); o != "" && !originSet[strings.ToLower(o)] {
			writeError(w, r, http.StatusForbidden, "forbidden_origin", "origin not allowed")
			return
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			writeError(w, r, http.StatusForbidden, "forbidden_origin", "cross-site request")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bearer is the token of the Authorization header, "" for none.
func bearer(r *http.Request) string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// authenticate takes the bearer header and nothing else: what a browser
// sends by itself goes to every port of 127.0.0.1, and a query string into logs.
func authenticate(a Authenticator, owner OwnerService, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		if token == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ultron"`)
			writeError(w, r, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		class, err := domain.ClassOwner, error(nil)
		if owner != nil && auth.IsOwnerToken(token) {
			watch := &ownerWatch{svc: owner, token: token, ended: owner.Ended()}
			_, ok, serr := owner.Session(r.Context(), token)
			if serr != nil {
				Add(r.Context(), "owner_error", serr.Error())
				writeError(w, r, http.StatusServiceUnavailable, "unavailable", "the owner's session could not be read")
				return
			}
			if !ok {
				err = auth.ErrInvalidToken
			}
			r = r.WithContext(context.WithValue(r.Context(), ownerKey{}, watch))
		} else {
			class, err = a.Authenticate(token)
		}
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ultron", error="invalid_token"`)
			writeError(w, r, http.StatusUnauthorized, "unauthorized", "invalid token")
			return
		}
		Add(r.Context(), "class", string(class))
		fromClient(next).ServeHTTP(w, r.WithContext(withClass(r.Context(), class)))
	})
}

// fromClient asks for the client header and a JSON body: what a page of
// another origin cannot send unasked.
func fromClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(ClientHeader) == "" {
			writeError(w, r, http.StatusForbidden, "missing_client_header", ClientHeader+" header required")
			return
		}
		if hasBody(r) {
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "body must be application/json")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		next.ServeHTTP(w, r)
	})
}

// require gates a handler on one capability of the caller's class.
func require(c domain.Capability, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !classOf(r.Context()).Allows(c) {
			writeError(w, r, http.StatusForbidden, "forbidden", "token class lacks "+string(c))
			return
		}
		next(w, r)
	})
}

func hasBody(r *http.Request) bool {
	return r.ContentLength > 0 || len(r.TransferEncoding) > 0
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[strings.ToLower(x)] = true
	}
	return m
}
