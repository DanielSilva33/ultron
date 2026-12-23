package lane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/egress"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// EntryLive is a step of what was sent on its way to the public site:
// Head is the commit, Exit the state, Live what was counted.
const EntryLive = "live"

const (
	fenceLive  = "live"
	fenceCut   = 124 // the fence's code for a check that says nothing about the site
	lookWait   = 10 * time.Second
	lookMost   = 64 << 10
	afterLooks = 3           // after a check, when nobody could look
	waitStep   = time.Minute // of a long wait: a newer send ends it
	liveLogMax = 8 << 20

	// otherHost is asked, by HEAD and with nothing of the project in it, only
	// when the site did not answer: is it the site, or this Mac? Every session
	// needs this one, so where it is out of reach the lane does nothing anyway.
	otherHost = "api.anthropic.com"
)

// askedNow is the Why of the journal's line where a block was set aside.
const askedNow = "a person asked for a look at once"

// checkWait bounds one check with the checkout and npm ci before it. It is
// this Mac's limit and says nothing about the site: the fence gives the check
// itself ten minutes.
var checkWait = 25 * time.Minute

// Verifier looks at a project's public site from outside the fence: it runs
// no code of the project, and takes nothing from the site but a commit id,
// numbers and whether they are as wanted.
type Verifier struct {
	Want   config.LaneLive
	Site   egress.Site
	Online func(ctx context.Context) bool // does another host answer?
	Sleep  func(ctx context.Context, d time.Duration)
}

func NewVerifier(want config.LaneLive) *Verifier {
	return &Verifier{Want: want, Site: egress.Site{Host: want.Host()}, Online: otherAnswers,
		Sleep: func(ctx context.Context, d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		}}
}

func otherAnswers(ctx context.Context) bool {
	_, err := request(ctx, egress.Site{Host: otherHost}, http.MethodHead, "/")
	return err == nil
}

// foldLive is where the newest send stands. One with no Tip was sent with no
// live block: nothing is awaited then, or the day the block is added would
// hold the lane for an old send.
func foldLive(es []Entry) (l dlane.Live) {
	for _, e := range es {
		switch {
		case e.Kind == EntrySent && e.Tip == "":
			l = dlane.Live{}
		case e.Kind == EntrySent:
			l = l.Next(e.Tip, e.At)
		case e.Kind == EntryLive && e.Live != nil && (e.Head == l.Head || e.Exit == dlane.LiveArriving && e.Live.First.IsZero()): // or LookAgain's, which names another
			l = *e.Live
			l.Head, l.State = e.Head, e.Exit
		}
	}
	return l
}

// LiveState is where the newest send of the project's folder dir stands.
func LiveState(dir string) (dlane.Live, error) {
	es, err := journalOf(dir).Read()
	return foldLive(es), err
}

func liveEntry(l dlane.Live, at time.Time) Entry {
	return Entry{At: at, Kind: EntryLive, Head: l.Head, Exit: l.State, Live: &l}
}

// live takes what was sent last to its verdict. It holds the step on purpose:
// nothing is sent, and no port is asked for, beside a check.
func (r Runner) live(ctx context.Context) {
	if r.Publish == nil || r.Publish.Live == nil || r.Publish.held() != nil {
		return
	}
	lctx, done := untilStopped(ctx, func() bool { return r.Publish.held() != nil })
	defer done()
	if err := r.verify(lctx); err != nil && lctx.Err() == nil {
		r.idle("%v", err)
	}
}

// addressTip is where main of the address is, if main here holds it.
func (r Runner) addressTip(ctx context.Context) (string, error) {
	tmp, err := os.MkdirTemp("", "ultron-publish-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "scratch")
	if err := r.Repo.scratch(ctx, dir); err != nil {
		return "", err
	}
	tip, err := r.Publish.remoteMain(ctx, dir)
	if err == nil && (tip == "" || !r.mainHolds(ctx, tip)) {
		err = fmt.Errorf("main of the address is at %.12q, which %s does not hold", tip, r.Repo.Main)
	}
	return tip, err
}

// LookAgain looks once more at what was sent last, whatever was said of it,
// or at what the operator pushed after it himself: main of the address says which.
// Where an executor runs, the look is its own: two would meet on the ports
// and in the journal. A block of the host stands, unless atOnce sets it aside.
// The error is for all but a pass.
func (r Runner) LookAgain(ctx context.Context, atOnce bool) (string, error) {
	if err := r.Publish.held(); err != nil {
		return "", err
	}
	es, err := r.journal().Read()
	if err != nil {
		return "", err
	}
	l := foldLive(es)
	head := or(l.Head, foldDebt(es).Sent)
	if head == "" {
		return "nothing was ever sent, so nothing is awaited", nil
	}
	if tip, err := r.addressTip(ctx); err == nil {
		head = tip
	} else {
		r.say("the last commit sent from here is looked at: %v", err)
	}
	was := sends(es)
	if es, err = r.journal().Read(); err != nil {
		return "", err
	}
	if l = foldLive(es); sends(es) != was { // sent while the address was asked, so its tip is the older one
		head = or(l.Head, foldDebt(es).Sent)
	}
	for _, d := range []string{"work", "log"} {
		if err := os.MkdirAll(filepath.Join(r.Dir, d), 0o700); err != nil {
			return "", err
		}
	}
	lock, err := os.OpenFile(LockPath(r.Dir), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	defer unlock(lock)
	runs := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
	checks := l.State == dlane.LiveChecking || l.State == dlane.LiveRed // no wait then, and its requests are not for nothing
	if runs && head == l.Head && l.State != "" && !l.Verdict() && (!atOnce || checks) {
		return "the executor has it in hand: " + liveSays(r.Project, l), nil
	}
	now, why := r.Now(), ""
	if atOnce {
		l.Until, l.Asked, why = time.Time{}, now, askedNow
	}
	l = l.Next(head, now)
	e := liveEntry(l, now)
	e.Why = why
	e.Tip = r.holdsSend(ctx, es, head)
	if err := r.journal().Append(e); err != nil {
		return "", err
	}
	if runs && l.Until.After(now) {
		return "the executor has it in hand: " + liveSays(r.Project, l), nil
	} else if runs {
		return fmt.Sprintf("the executor looks at %.12s at its next step: ultron lane status %s", head, r.Project), nil
	}
	r.said = map[string]time.Time{}
	r.live(ctx)
	if l, err = LiveState(r.Dir); err != nil {
		return "", err
	}
	if says := liveSays(r.Project, l); l.State == dlane.LivePass {
		return says, nil
	} else if why := r.Publish.held(); why != nil {
		return "", fmt.Errorf("%s: %w", says, why)
	} else {
		return "", errors.New(says)
	}
}

// holdsSend is the newest send that head holds, "" for none: the verdict on
// head is a word about what that one carried.
func (r Runner) holdsSend(ctx context.Context, es []Entry, head string) string {
	for _, e := range slices.Backward(es) {
		if e.Kind != EntrySent || e.Tip == "" {
			continue
		}
		if in, err := ancestor(ctx, r.Repo.Path, e.Tip, head); in && err == nil {
			return e.Tip
		}
	}
	return ""
}

func sends(es []Entry) (n int) {
	for _, e := range es {
		if e.Kind == EntrySent {
			n++
		}
	}
	return n
}

func (r Runner) verify(ctx context.Context) (err error) {
	l, err := LiveState(r.Dir)
	if err != nil || l.State == "" || l.Verdict() {
		return err
	}
	kept := l // as the journal has it
	l = r.resume(l)
	keep := func() error {
		kept = l
		return r.journal().Append(liveEntry(l, r.Now()))
	}
	defer func() { // what was used of the bound outlives a stop
		if l.Looked == kept.Looked && l.Blind == kept.Blind {
			return
		}
		if now, e := LiveState(r.Dir); e == nil && now.Head == l.Head && !now.Since.Equal(l.Since) {
			return // a look by hand began anew, and is not undone
		}
		err = errors.Join(err, keep())
	}()
	sleep, awake := r.awake(r.Awake), true
	defer func() { sleep() }()
	if l.First.IsZero() {
		if err := os.Remove(r.liveLog(l.Head)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	var told time.Time
	for {
		if l.Until.After(r.Now()) && !l.Until.Equal(told) {
			told = l.Until
			r.say("%s: %s", r.Project, liveSays(r.Project, l))
		}
		next := r.liveStep(ctx, l)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now, err := LiveState(r.Dir)
		if err != nil {
			return err
		}
		if now.Head != l.Head || !now.Since.Equal(l.Since) {
			if now.Head != l.Head {
				r.say("%.12s is not looked at any more: a newer send took its place", l.Head)
			}
			if kept, l = now, r.resume(now); l.State == "" || l.Verdict() {
				return nil
			}
			continue
		}
		l = next
		if l.State != kept.State || l.Status != kept.Status || l.Other != kept.Other || !l.Until.Equal(kept.Until) || (l.Blind > 0) != (kept.Blind > 0) {
			if err := keep(); err != nil {
				return err
			}
		}
		if l.Verdict() {
			r.say("%s: %s", r.Project, liveSays(r.Project, l))
			return nil
		}
		if on := l.Blind <= afterLooks; on != awake { // with no network for hours the Mac may sleep
			if sleep(); on {
				sleep = r.awake(r.Awake)
			} else {
				sleep = func() {}
			}
			awake = on
		}
	}
}

// resume is l for a process that has not looked itself. A smoke cut short, by
// a stop or by a newer send, met a block that only its relay wrote down.
func (r Runner) resume(l dlane.Live) dlane.Live {
	now := r.Now()
	from := now.Add(-egress.BlockMost)
	if l.Asked.After(from) {
		from = l.Asked
	}
	word, err := egress.ReadWord(filepath.Join(r.Dir, "egress.jsonl"), r.Publish.Live.Want.Host(), from)
	if err != nil {
		r.idle("what the relay wrote of the last check cannot be read: %v", err)
	}
	return l.Resume().Heed(word.Until, now)
}

// liveStep is one look, one check, or the pause before the second check.
func (r Runner) liveStep(ctx context.Context, l dlane.Live) dlane.Live {
	v := r.Publish.Live
	switch l.State {
	case dlane.LiveRed:
		v.Sleep(ctx, dlane.LiveAgain)
		l.State = dlane.LiveChecking
		return l
	case dlane.LiveChecking:
		l.Log = filepath.Base(r.liveLog(l.Head))
		c := r.liveCheck(ctx, l.Head)
		var after dlane.LiveLook
		for n := 0; n < afterLooks && c.Until.IsZero() && after.Status == 0 && after.Until.IsZero() && ctx.Err() == nil; n++ {
			if n > 0 {
				v.Sleep(ctx, dlane.LiveStep)
			}
			after = r.look(ctx, l.Head)
		}
		l = l.Checked(c, after, r.Now())
	default:
		wait := max(0, l.Pause(), l.Until.Sub(r.Now()))
		if wait > waitStep {
			v.Sleep(ctx, waitStep)
			return l.Waited(waitStep)
		}
		if v.Sleep(ctx, wait); ctx.Err() != nil {
			return l
		}
		l = l.Look(r.look(ctx, l.Head), r.Now(), time.Duration(v.Want.ArriveMinutes)*time.Minute)
	}
	l.Foreign = l.Other != "" && !r.mainHolds(ctx, l.Other)
	return l
}

func (r Runner) mainHolds(ctx context.Context, sha string) bool {
	in, err := ancestor(ctx, r.Repo.Path, sha, "refs/heads/"+r.Repo.Main)
	return in && err == nil // git does not know a stranger's commit at all
}

// answer is what a site sent: its text goes no further than the live log.
type answer struct {
	status int
	header http.Header
	body   []byte
	why    string // there is none
}

func request(ctx context.Context, site egress.Site, method, path string) (a answer, err error) {
	ctx, cancel := context.WithTimeout(ctx, lookWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+site.Host+path, nil)
	if err != nil {
		return a, err
	}
	t := site.Transport()
	t.DisableKeepAlives = true // each look finds its own way
	defer t.CloseIdleConnections()
	resp, err := t.RoundTrip(req) // follows no redirect
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, lookMost+1))
	return answer{status: resp.StatusCode, header: resp.Header, body: b}, err
}

// ask is one request to the site. With no answer, reached says whose fault
// it is: true for the site's. A bad certificate and a private address are
// asked about too, for a captive portal gives both.
func (v Verifier) ask(ctx context.Context, method, path string) (a answer, reached bool) {
	a, err := request(ctx, v.Site, method, path)
	if err == nil {
		return a, true
	}
	return answer{why: err.Error()}, v.Online(ctx)
}

func (r Runner) look(ctx context.Context, head string) (k dlane.LiveLook) {
	v := r.Publish.Live
	a, reached := v.ask(ctx, http.MethodGet, v.Want.Commit.Path)
	k = dlane.LiveLook{Answered: reached, Status: a.status}
	if until := egress.Blocked(a.status, a.header, r.Now()); !until.IsZero() {
		r.logLive(head, "look: status %d: the host blocks this Mac's checks, and is left alone until %s", a.status, until.Format(time.RFC3339))
		return dlane.LiveLook{Until: until}
	}
	if a.status == http.StatusOK {
		if s, _ := field(a.body, v.Want.Commit.Field).(string); domain.IsSHA(s) {
			k.Commit = s
		}
	}
	if n, err := strconv.ParseUint(a.header.Get("Age"), 10, 31); err == nil {
		k.Age = int(n)
	}
	r.logLive(head, "look: answered %v, status %d, commit %q, age %q, x-vercel-cache %q, x-vercel-id %q, location %q %s", reached, a.status, k.Commit,
		a.header.Get("Age"), a.header.Get("X-Vercel-Cache"), a.header.Get("X-Vercel-Id"), a.header.Get("Location"), a.why)
	return k
}

// field is what the dotted path leads to in a JSON object, nil for nothing.
func field(body []byte, path string) (v any) {
	if len(body) > lookMost || json.Unmarshal(body, &v) != nil {
		return nil
	}
	for name := range strings.SplitSeq(path, ".") {
		m, _ := v.(map[string]any)
		v = m[name]
	}
	return v
}

func (r Runner) liveCheck(ctx context.Context, head string) dlane.LiveCheck {
	if len(r.Publish.Live.Want.Smoke) > 0 {
		return r.smoke(ctx, head)
	}
	return r.requests(ctx, head)
}

// smoke runs the project's own check at the sent commit, behind the fence,
// where the site is all it reaches.
func (r Runner) smoke(ctx context.Context, head string) (c dlane.LiveCheck) {
	dir := filepath.Join(r.Dir, "work", "live-"+head[:12])
	defer func() { _ = gaterun.Remove(dir) }()
	tctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	err := gaterun.Remove(dir)
	if err == nil {
		err = card.Checkout(tctx, r.Repo.Path, head, dir)
	}
	if err != nil {
		r.logLive(head, "the check did not run: %v", err)
		return c
	}
	out, end, err := r.openLiveLog(head)
	if err != nil {
		return c
	}
	from := r.Now()
	code, said, err := r.fenced(tctx, out, fenceLive, dir, true, r.Publish.Live.Want.Smoke...)
	end()
	switch {
	case err != nil:
		r.logLive(head, "the check did not run: %v", err)
		return c
	}
	r.logLive(head, "check: exit %d %s", code, said)
	word, err := egress.ReadWord(filepath.Join(r.Dir, "egress.jsonl"), r.Publish.Live.Want.Host(), from)
	if err != nil {
		r.logLive(head, "what the relay wrote of it cannot be read: %v", err)
	}
	return dlane.LiveCheck{Ran: code >= 0 && code != fenceCut, Exit: code, Until: word.Until, Flooded: word.Flooded} // below 0 the fence itself died
}

// requests asks each request of the block. Exit is how many were not
// answered as they must be.
func (r Runner) requests(ctx context.Context, head string) dlane.LiveCheck {
	v, c := r.Publish.Live, dlane.LiveCheck{Ran: true}
	for _, q := range v.Want.Requests {
		a, reached := v.ask(ctx, q.Method, q.Path)
		if a.status == 0 { // once is no proof, whoever else answers a moment later
			r.logLive(head, "%s %s: no answer, another host answers: %v: %s", q.Method, q.Path, reached, a.why)
			return dlane.LiveCheck{}
		}
		if until := egress.Blocked(a.status, a.header, r.Now()); !until.IsZero() {
			r.logLive(head, "%s %s: status %d: the host blocks this Mac's checks, and is left alone until %s", q.Method, q.Path, a.status, until.Format(time.RFC3339))
			return dlane.LiveCheck{Until: until}
		}
		good := a.status == q.Status
		for name, want := range q.Fields {
			good = good && field(a.body, name) == want
		}
		if !good {
			c.Exit++
		}
		r.logLive(head, "%s %s: status %d, as wanted: %v %s", q.Method, q.Path, a.status, good, a.why)
	}
	return c
}

func (r Runner) liveLog(head string) string {
	return filepath.Join(r.Dir, "log", fmt.Sprintf("live-%.12s.log", head))
}

func (r Runner) openLiveLog(head string) (*Log, func(), error) {
	f, err := os.OpenFile(r.liveLog(head), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, nil, err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	l := &Log{W: f, Left: liveLogMax - int(size)}
	return l, func() {
		_, _ = l.Write([]byte("\n")) // a last line with no end
		_ = f.Close()
	}, nil
}

// logLive notes one line of evidence. A log that cannot be written changes
// no verdict.
func (r Runner) logLive(head, format string, args ...any) {
	if l, end, err := r.openLiveLog(head); err == nil {
		fmt.Fprintf(l, "%s "+format, append([]any{r.Now().UTC().Format(time.RFC3339)}, args...)...)
		end()
	}
}

// liveSays is l in one line, of commit ids and numbers alone.
func liveSays(project string, l dlane.Live) string {
	site := "the site does not answer"
	switch {
	case l.Answered == 0:
		site = "no answer yet"
	case l.Status != 0 && l.Status != http.StatusOK:
		site = fmt.Sprintf("the site answers %d", l.Status)
	case l.Status != 0 && l.Other == "":
		site = "the site names no commit"
	case l.Status != 0:
		site = fmt.Sprintf("the site says %.12s", l.Other)
		if l.Foreign {
			site += ", which main does not hold"
		}
	}
	red := fmt.Sprintf("(exit %d, log/%s)", l.Exit, l.Log)
	s := fmt.Sprintf("%.12s ", l.Head)
	switch l.State {
	case "":
		return "nothing is awaited"
	case dlane.LiveChecking:
		return s + "is there, its check runs"
	case dlane.LiveRed:
		return s + "is there, its check was red " + red + " and runs once more"
	case dlane.LivePass:
		if s += "is live, its check is green"; l.Reds > 0 {
			s += ", after a red one " + red
		}
		return s
	case dlane.LiveFail:
		if l.Why == dlane.LiveAsksTooMuch {
			s += fmt.Sprintf("is there, and the smoke asks too much of the site: over %d requests (log/%s)", egress.RelayMost, l.Log)
			break
		}
		s += "is there, and its check was red twice " + red
	case dlane.LiveNever:
		if l.Moved >= dlane.LiveMoves {
			s += "does not stay there: " + site
		} else {
			s += fmt.Sprintf("is not there: %d answers in %s, %s", l.Answered, l.Used.Round(time.Second), site)
		}
	case dlane.LiveUnchecked:
		if l.Why == dlane.LiveHostBlocks {
			s += "could not be checked: the host blocks this Mac's checks, which says nothing about the site"
		} else if l.Why == dlane.LiveNoAnswer {
			s += fmt.Sprintf("could not be looked for: the site gave no answer, and another host did, for %s. It is down, or this Mac's way to it is", l.Silent.Round(time.Second))
		} else if l.NotRuns >= dlane.MaxNotRuns {
			s += fmt.Sprintf("is there, and its check could not run %d times (log/%s)", l.NotRuns, l.Log)
		} else {
			s += "could not be looked for in a day: this Mac had no way out, or one that comes and goes"
		}
	default:
		s += "is awaited since " + l.Since.UTC().Format("01-02 15:04Z")
		if l.Why == dlane.LiveHostBlocks {
			return fmt.Sprintf("%s: the host blocks this Mac's checks, and is left alone until %s: ultron lane live %s --now looks at once", s, l.Until.UTC().Format("01-02 15:04Z"), project)
		} else if l.Blind > 0 {
			return s + ": this Mac has no way out now"
		} else if l.NotRuns > 0 {
			return fmt.Sprintf("%.12s was there, and its check could not run %d times (log/%s): it is tried again", l.Head, l.NotRuns, l.Log)
		}
		return fmt.Sprintf("%s: %d answers, %s", s, l.Answered, site)
	}
	return fmt.Sprintf("%s. Sends are held: ultron lane live %s looks again, ultron lane publish %s sends anyway", s, project, project)
}

// LiveStatus is the line of `lane status` about it, from the journal alone.
func LiveStatus(dir, project string) (string, error) {
	l, err := LiveState(dir)
	return told("live: " + liveSays(project, l)), err
}
