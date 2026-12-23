package httpapi

import (
	"context"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Pinger reports database health.
type Pinger interface {
	Ping(ctx context.Context) error
}

type Deps struct {
	Log            *slog.Logger
	Auth           Authenticator
	Owner          OwnerService // nil: no browser is the owner's
	DB             Pinger
	AllowedHosts   []string
	AllowedOrigins []string
	UI             fs.FS // nil in an API-only build
	Version        string
	Dirty, Built   string          // of the build, as `ultron version` prints them
	Ingest         Ingester        // nil: no ingest route
	Usage          UsageIngester   // nil: no usage route
	Limits         LimitsIngester  // nil: no limits ingest route
	Docs           DocIngester     // nil: no doc upsert route
	Turns          TurnIngester    // nil: no turns route
	TurnPurge      TurnPurger      // nil: no turn purge
	TurnSearch     TurnSearcher    // nil: no turn search
	Read           Reader          // nil: no read routes
	Stream         Streamer        // nil: no /v1/stream
	Memory         MemoryService   // nil: no memory routes
	Search         Searcher        // nil: no search routes
	SearchLog      SearchLogger    // nil: no search is logged
	Searches       SearchLogReader // nil: no search log routes
	Report         Reporter        // nil: no report routes
	Items          ItemService     // nil: no item routes and no board
	ItemNotify     ItemNotifier    // nil: no page hears that an item moved
	Ideas          IdeaService     // nil: no idea is taken
	ItemLease      time.Duration   // of a claim, as the sweeper has it; 0: none ends
	Signals        SignalService   // nil: no signal route
	Gate           GateService     // nil: no gate route
	Starts         StartService    // nil: no run start check or repair
	StreamOptions  StreamOptions
}

func withClass(ctx context.Context, c domain.Class) context.Context {
	return context.WithValue(ctx, keyClass, c)
}

func classOf(ctx context.Context) domain.Class {
	c, _ := ctx.Value(keyClass).(domain.Class)
	return c
}

// NewRouter wires every route. Order, outermost first: wide event → Host and
// Origin guard → mux → (on /v1) auth, client header, JSON body → capability.
func NewRouter(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz(d.DB, map[string]string{"version": d.Version, "dirty": d.Dirty, "built": d.Built}))

	v1 := http.NewServeMux()
	v1.HandleFunc("GET /v1/whoami", whoami)
	if d.Ingest != nil {
		v1.Handle("POST "+api.IngestPath, require(domain.CapIngest, ingestSpool(d.Ingest)))
	}
	if d.Usage != nil {
		v1.Handle("POST "+api.UsagePath, require(domain.CapIngest, ingestUsage(d.Usage)))
	}
	if d.Limits != nil {
		v1.Handle("POST "+api.LimitsPath, require(domain.CapIngest, ingestLimits(d.Limits)))
	}
	if d.Turns != nil {
		v1.Handle("POST "+api.TurnsPath, require(domain.CapIngest, ingestTurns(d.Turns)))
	}
	if d.TurnPurge != nil {
		v1.Handle("POST "+api.TurnPurgePath, require(domain.CapCurate, purgeTurns(d.TurnPurge)))
	}
	if d.TurnSearch != nil {
		v1.Handle("POST "+api.TurnSearchPath, require(domain.CapSearch, searchTurns(d.TurnSearch)))
	}
	if d.Docs != nil {
		v1.Handle("POST "+api.DocsPath, require(domain.CapIngest, ingestDoc(d.Docs)))
		v1.Handle("POST "+api.DocRootPath, require(domain.CapIngest, docRoot(d.Docs)))
	}
	if d.Read != nil {
		for pattern, h := range map[string]http.HandlerFunc{
			"GET /v1/projects":            listProjectSummaries(d.Read),
			"GET /v1/projects/{slug}":     getProject(d.Read),
			"GET /v1/runs":                listRuns(d.Read),
			"GET /v1/runs/{id}":           getRun(d.Read),
			"GET /v1/sessions/{id}/usage": getSessionUsage(d.Read),
			"GET /v1/limits":              getLimits(d.Read),
			"GET /v1/spend":               getSpend(d.Read),
			"GET " + api.MeterStepsPath:   getMeterSteps(d.Read),
		} {
			v1.Handle(pattern, require(domain.CapRead, h))
		}
	}
	if d.Starts != nil {
		v1.Handle("GET "+api.RunStartsPath, require(domain.CapRead, getRunStarts(d.Starts)))
		v1.Handle("POST "+api.RunStartsPath, require(domain.CapCurate, moveRunStarts(d.Starts)))
	}
	if d.Memory != nil {
		memoryRoutes(v1, d.Memory)
	}
	if d.Search != nil {
		searchRoutes(v1, d.Search, d.SearchLog)
	}
	if d.Searches != nil {
		searchLogRoutes(v1, d.Searches)
	}
	if d.Report != nil {
		reportRoutes(v1, d.Report)
	}
	if d.Items != nil {
		itemRoutes(v1, d.Items, d.ItemNotify, d.ItemLease)
	}
	if d.Ideas != nil {
		ideaRoutes(v1, d.Ideas, d.ItemNotify, d.ItemLease)
	}
	if d.Signals != nil {
		signalRoutes(v1, d.Signals)
	}
	if d.Gate != nil {
		gateRoutes(v1, d.Gate)
	}
	if d.Stream != nil {
		v1.Handle("GET /v1/stream", require(domain.CapRead, streamEvents(d.Stream, d.StreamOptions)))
	}
	v1.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "not_found", "no such route")
	})
	if d.Owner != nil {
		ownerRoutes(mux, v1, d.Owner)
	}
	mux.Handle("/v1/", authenticate(d.Auth, d.Owner, routeRecorder{v1}))

	mux.Handle("/", uiHandler(d.UI))
	return wideEvent(d.Log, hostGuard(d.AllowedHosts, d.AllowedOrigins, securityHeaders(mux)))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		next.ServeHTTP(w, r)
	})
}

func healthz(db Pinger, build map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			Add(r.Context(), "db_error", err.Error())
			writeJSON(w, http.StatusServiceUnavailable, healthBody(build, "degraded", "down"))
			return
		}
		writeJSON(w, http.StatusOK, healthBody(build, "ok", "ok"))
	}
}

func healthBody(build map[string]string, status, db string) map[string]string {
	body := maps.Clone(build)
	body["status"], body["db"] = status, db
	return body
}

func whoami(w http.ResponseWriter, r *http.Request) {
	c := classOf(r.Context())
	caps := []domain.Capability{}
	for _, cap := range []domain.Capability{domain.CapIngest, domain.CapRead, domain.CapPropose, domain.CapCurate, domain.CapSearch, domain.CapAnswer, domain.CapSuggest} {
		if c.Allows(cap) {
			caps = append(caps, cap)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"class": c, "capabilities": caps})
}
