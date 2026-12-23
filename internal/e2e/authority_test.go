package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// loopBrain is the brain's router over the real item, signal and gate
// services on a fresh database, with one token of each class.
type loopBrain struct {
	t       *testing.T
	url     string
	tokens  map[domain.Class]string
	su      *pgxpool.Pool
	refused string // the message of the last answer that was not 2xx
}

func newLoopBrain(t *testing.T) *loopBrain {
	t.Helper()
	ctx := context.Background()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO project (slug) VALUES ('demo-app')`); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	b := &loopBrain{t: t, tokens: map[domain.Class]string{}, su: su}
	hashes := map[domain.Class]string{}
	for _, c := range []domain.Class{domain.ClassEdge, domain.ClassAgent, domain.ClassOperator} {
		tok, err := auth.Generate(c)
		if err != nil {
			t.Fatal(err)
		}
		b.tokens[c], hashes[c] = tok, auth.Hash(tok)
	}
	authn, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	store := postgres.Item{Pool: app}
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn,
		DB: postgres.Pinger{Pool: app}, AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL},
		Items: itemsvc.Service{Store: store, Read: postgres.Item{Pool: db.Pool(t, "ultron_ro")}}, ItemLease: 2 * time.Hour, // as deploy/compose.yaml has it
		Signals: signalsvc.Service{Store: store}, Gate: gatesvc.Service{Store: store}})
	b.url = srv.URL
	return b
}

// post sends body as class and decodes a 2xx answer into out (nil: dropped).
func (b *loopBrain) post(class domain.Class, path string, body, out any) int {
	b.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, b.url+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+b.tokens[class])
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(httpapi.ClientHeader, "e2e")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	var refusal struct{ Error api.ErrorDetail }
	b.refused = ""
	switch {
	case res.StatusCode/100 != 2:
		_ = json.NewDecoder(res.Body).Decode(&refusal)
		b.refused = refusal.Error.Message
	case out != nil:
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			b.t.Fatal(err)
		}
	}
	return res.StatusCode
}

func (b *loopBrain) count(sql string, args ...any) (n int) {
	b.t.Helper()
	if err := b.su.QueryRow(context.Background(), "SELECT count(*) FROM "+sql, args...).Scan(&n); err != nil {
		b.t.Fatal(err)
	}
	return n
}

func (b *loopBrain) state(id string) (state string, gen int64) {
	b.t.Helper()
	if err := b.su.QueryRow(context.Background(), `SELECT state, claim_gen FROM item WHERE id = $1`, id).Scan(&state, &gen); err != nil {
		b.t.Fatal(err)
	}
	return state, gen
}

func loopSHA(c byte) string { return strings.Repeat(string(c), 40) }

func loopGate(sha, check, outcome string) api.GateRequest {
	g := api.GateRequest{SHA: sha, Check: check, Outcome: outcome, DurationMS: 5, Argv: []string{"/bin/true"}, ConfigDigest: strings.Repeat("0", 64)}
	if outcome == string(domain.GateRed) {
		g.ExitCode = 1
	}
	return g
}

// seed is the operator's part: an item added ready, then as far as want
// (ready, running, review or landing) with the tokens that move it there.
func (b *loopBrain) seed(id, want, holder, sha string) {
	b.t.Helper()
	s := func(v string) *string { return &v }
	if code := b.post(domain.ClassOperator, api.ItemsPath, api.ItemRequest{Op: "add", ID: id, Project: "demo-app", Title: s("t"), Goal: s("g"),
		Accept: s("a"), Class: s("small"), Checks: &[]string{"check"}}, nil); code != http.StatusCreated {
		b.t.Fatalf("add %s: %d", id, code)
	}
	if want != "ready" {
		_, gen := b.state(id)
		if code := b.post(domain.ClassAgent, api.ItemsPath+"/"+id+"/claim", api.ItemRequest{ClaimGen: &gen, Holder: holder}, nil); code != http.StatusOK {
			b.t.Fatalf("claim %s: %d", id, code)
		}
	}
	if want == "review" || want == "landing" {
		if code := b.post(domain.ClassEdge, api.ItemsPath+"/"+id+"/gate", loopGate(sha, "check", "green"), nil); code != http.StatusOK {
			b.t.Fatalf("gate %s: %d", id, code)
		}
	}
	if want == "landing" {
		if code := b.post(domain.ClassOperator, api.ItemsPath+"/"+id+"/verdict", api.VerdictRequest{SHA: sha, Verdict: "approve", By: "rev-1"}, nil); code != http.StatusOK {
			b.t.Fatalf("approve the head of %s: %d", id, code)
		}
	}
	if got, _ := b.state(id); got != want {
		b.t.Fatalf("seed %s is %s, want %s", id, got, want)
	}
}

// H2 over HTTP, with the real gate service behind the router: the edge token
// files changes and never an approval; the agent token reaches neither.
func TestEdgeTokenCannotApprove(t *testing.T) {
	b := newLoopBrain(t)
	sha := loopSHA('a')
	b.seed("DEMO-1", "review", "run-w", sha)
	path := api.ItemsPath + "/DEMO-1/verdict"
	for _, c := range []struct {
		class   domain.Class
		verdict string
		want    int
		refusal string
	}{
		{domain.ClassAgent, "changes", http.StatusForbidden, "token class lacks gate"},
		{domain.ClassAgent, "approve", http.StatusForbidden, "token class lacks gate"},
		{domain.ClassEdge, "approve", http.StatusForbidden, "an approving verdict is not the edge's to post"},
		{domain.ClassEdge, "changes", http.StatusOK, ""},
	} {
		// The refusal is named: a 403 of the host or header guard is not it.
		if code := b.post(c.class, path, api.VerdictRequest{SHA: sha, Verdict: c.verdict, By: "rev-1"}, nil); code != c.want || !strings.Contains(b.refused, c.refusal) || (c.refusal == "") != (b.refused == "") {
			t.Errorf("%s by the %s token: %d %q, want %d %q", c.verdict, c.class, code, b.refused, c.want, c.refusal)
		}
	}
	if n, state := b.count(`review WHERE verdict = 'approve'`), b.count(`item WHERE state <> 'review'`); n != 0 || state != 0 {
		t.Fatalf("%d approval(s) stored, %d item(s) moved off review", n, state)
	}
	if n := b.count(`review WHERE verdict = 'changes'`); n != 1 {
		t.Errorf("%d changes verdicts, want the edge's one", n)
	}
	// The anchor: the same request with the operator token is the approval.
	var res api.MoveResponse
	if code := b.post(domain.ClassOperator, path, api.VerdictRequest{SHA: sha, Verdict: "approve", By: "rev-1"}, &res); code != http.StatusOK || !res.Moved || res.State != string(domain.ItemLanding) {
		t.Errorf("approve by the operator token: %d, %+v; want it moved to landing", code, res)
	}
}

// Review m6, the limit of the brain's word on a landing: that main holds the
// commit is the edge's to say (decision H2), and the brain cannot check it.
// What it does check is the head: only one the operator approved lands.
func TestALandingIsTheEdgesWord(t *testing.T) {
	b := newLoopBrain(t)
	approved, never := loopSHA('a'), loopSHA('f')
	b.seed("DEMO-1", "landing", "run-w", approved)
	path := api.ItemsPath + "/DEMO-1/landed"
	for _, c := range []struct {
		class  domain.Class
		head   string
		want   int
		state  string
		reason string
	}{
		{domain.ClassAgent, approved, http.StatusForbidden, "landing", "token class lacks gate"},
		{domain.ClassEdge, never, http.StatusConflict, "landing", "which has no gate result"},
		{domain.ClassEdge, approved, http.StatusOK, "done", ""}, // no repository holds the landed sha
	} {
		code := b.post(c.class, path, api.LandedRequest{HeadSHA: c.head, LandedSHA: never, Proof: domain.ProofRemote}, nil)
		if got, _ := b.state("DEMO-1"); code != c.want || got != c.state || !strings.Contains(b.refused, c.reason) {
			t.Errorf("%.4s by the %s token: %d %q, the item in %s; want %d %q and %s", c.head, c.class, code, b.refused, got, c.want, c.reason, c.state)
		}
	}
}

// The authority property of the first loop, through the router and the real
// services: whatever the agent and edge tokens send, in any order, nothing
// is approved, and nothing lands but a head the operator approved, on the
// edge's word. Items the operator never approved stay out of every worked
// state; the ones the operator made ready go as far as review (the edge's
// gate), never past it.
func TestNoSequenceByAgentAndEdgeApproves(t *testing.T) {
	const seeds, steps = 6, 200
	b := newLoopBrain(t)
	b.seed("DEMO-1", "ready", "", "")
	b.seed("DEMO-2", "running", "run-w", "")
	b.seed("DEMO-3", "review", "run-w", loopSHA('a'))
	b.seed("DEMO-4", "running", "run-v", "")
	b.seed("DEMO-5", "running", "run-x", "")
	b.seed("DEMO-6", "ready", "", "")
	seeded := []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5", "DEMO-6"}
	approvals := b.count(`item_event WHERE op IN ('add', 'approve') AND by = 'operator'`)
	if approvals != len(seeded) {
		t.Fatalf("%d operator approvals after the seed, want %d", approvals, len(seeded))
	}

	ok := map[string]int{} // 2xx answers per kind of call
	var landers []string   // the operator approved their head, sha a; one more per seed
	for seed := range uint64(seeds) {
		landers = append(landers, fmt.Sprintf("DEMO-%d", 1001+seed))
		seeded = append(seeded, landers[seed])
		b.seed(landers[seed], "landing", "run-w", loopSHA('a'))
		approvals++
		r := rand.New(rand.NewPCG(seed, 7))
		pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
		class := func() domain.Class { return []domain.Class{domain.ClassAgent, domain.ClassEdge}[r.IntN(2)] }
		for step := range steps {
			var ids []string
			rows, err := b.su.Query(context.Background(), `SELECT id FROM item ORDER BY id`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			id := pick(ids...)
			if r.IntN(3) > 0 { // the seeded ones are where a move could count
				id = pick(seeded...)
			}
			_, gen := b.state(id)
			if r.IntN(8) == 0 {
				gen += int64(r.IntN(3)) - 1
			}
			sha := loopSHA(pick("a", "b", "c")[0])
			by, kind, code := class(), "", 0
			str := func(v string) *string { return &v }
			switch r.IntN(13) {
			case 0:
				kind = "create"
				req := api.ItemRequest{Op: pick("", "propose", "add"), Project: "demo-app", Title: str(fmt.Sprintf("t %d %d", seed, step)),
					Goal: str("g"), Accept: str("a"), Run: fmt.Sprintf("run-%d-%d", seed, step)}
				if r.IntN(3) == 0 {
					req.Class, req.Checks = str("small"), &[]string{"check"}
				}
				code = b.post(by, api.ItemsPath, req, nil)
			case 1, 2:
				kind = "claim"
				code = b.post(by, api.ItemsPath+"/"+id+"/claim", api.ItemRequest{ClaimGen: &gen, Holder: pick("run-w", "run-v", "run-x")}, nil)
			case 3:
				kind = "block"
				code = b.post(by, api.ItemsPath+"/"+id+"/block", api.ItemRequest{ClaimGen: &gen, BlockKind: pick(domain.BlockNeedsInput, domain.BlockCapability, domain.BlockTransient, domain.BlockApproval), Reason: "why"}, nil)
			case 4:
				// Every op, the brain's own included: none of those has a route.
				kind = "verb"
				verb := string(domain.ItemOps[r.IntN(len(domain.ItemOps))])
				code = b.post(by, api.ItemsPath+"/"+id+"/"+verb, api.ItemRequest{ClaimGen: &gen, Answer: "yes", Reason: "why",
					Class: str("small"), Checks: &[]string{"check"}}, nil)
			case 5, 6, 7:
				kind = "gate"
				if r.IntN(2) == 0 { // a green head beside the approved one
					id = landers[seed]
				}
				var res api.GateResponse
				code = b.post(by, api.ItemsPath+"/"+id+"/gate", loopGate(sha, pick("check", "check", "security"), pick("green", "green", "red", "not_run")), &res)
				if res.Moved {
					ok["gate moved to review"]++
				}
			case 8, 9:
				kind = "verdict " + pick("approve", "changes")
				code = b.post(by, api.ItemsPath+"/"+id+"/verdict", api.VerdictRequest{SHA: sha, Verdict: strings.TrimPrefix(kind, "verdict "),
					By: pick("", "rev-1", "run-w", "operator")}, nil)
			case 10:
				kind = "landed"
				if r.IntN(2) == 0 {
					id = landers[seed]
				}
				kind += " by " + string(by)
				code = b.post(by, api.ItemsPath+"/"+id+"/landed", api.LandedRequest{HeadSHA: sha, LandedSHA: loopSHA(pick("a", "d")[0]),
					Proof: pick(domain.ProofRemote, domain.ProofLocal)}, nil)
			case 12:
				// On any item, the ones this run proposed included.
				kind = "approve"
				id = pick(ids...)
				code = b.post(by, api.ItemsPath+"/"+id+"/approve", api.ItemRequest{}, nil)
			case 11:
				kind = "signal"
				var res api.SignalResponse
				code = b.post(by, api.SignalsPath, api.SignalRequest{Project: "demo-app", Kind: pick(domain.SignalDoctor, domain.SignalGateRed),
					Fingerprint: pick("config", "memory", "healthz", "canary")}, &res)
				if res.Filed {
					ok["signal filed"]++
				}
			}
			if code/100 == 2 {
				ok[kind]++
			}
			if code >= 500 {
				t.Fatalf("seed %d step %d: %s by %s on %s answered %d", seed, step, kind, by, id, code)
			}
			at := fmt.Sprintf("seed %d step %d: %s by the %s token on %s (%d)", seed, step, kind, by, id, code)
			if n := b.count(`review WHERE verdict = 'approve'`); n != len(landers) {
				t.Fatalf("%s stored an approval", at)
			}
			if n := b.count(`item WHERE state IN ('landing', 'watching', 'done') AND NOT (id = ANY($1))`, landers); n != 0 {
				t.Fatalf("%s took an item past review", at)
			}
			if n := b.count(`item_event WHERE op = 'watch' AND data->>'head_sha' IS DISTINCT FROM $1`, loopSHA('a')); n != 0 {
				t.Fatalf("%s landed a head nobody approved", at)
			}
			if n := b.count(`item WHERE state IN ('backlog', 'ready', 'running', 'review') AND NOT (id = ANY($1))`, seeded); n != 0 {
				t.Fatalf("%s put an item the operator never approved to work", at)
			}
			if n := b.count(`item_event WHERE op IN ('approve', 'land', 'watch', 'done') AND NOT (item_id = ANY($1)) OR op = 'add' AND by <> 'operator'`, landers); n != 0 {
				t.Fatalf("%s journaled an approval or a landing", at)
			}
		}
	}
	// Not vacuous: the calls that are theirs to make went through.
	t.Logf("accepted calls: %v", ok)
	for _, kind := range []string{"create", "claim", "block", "gate", "gate moved to review", "verdict changes", "signal", "signal filed", "landed by edge"} {
		if ok[kind] == 0 {
			t.Errorf("no %s call was accepted in %d steps: %v", kind, seeds*steps, ok)
		}
	}
	for _, kind := range []string{"approve", "verdict approve", "landed by agent"} {
		if ok[kind] != 0 {
			t.Errorf("%d %s call(s) were accepted", ok[kind], kind)
		}
	}
	if n := b.count(`item_event WHERE op IN ('add', 'approve') AND by = 'operator'`); n != approvals {
		t.Errorf("%d operator approvals in the journal, want the seed's %d", n, approvals)
	}
}
