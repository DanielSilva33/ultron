package lane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/research"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// Publisher sends what landed to the project's public address:
// one commit, to main, never forced. No session and no gate runs its code,
// and a landing stands whatever comes of it.
type Publisher struct {
	Project string
	Repo    Repo
	Dir     string // the project's folder under the lane's root
	Address string
	// Helper gives git's credential.helper for the one process that needs a
	// login. The login itself never passes through here.
	Helper     func() (string, error)
	Home, User string      // what names this Mac in a path
	Halted     func() bool // read last, before the send; nil: never
	// Allowed says why Address may not be sent to any more: the files that
	// name it may have changed since. Read with Halted; nil: never.
	Allowed func() error
	Now     func() time.Time
	Live    *Verifier // looks at the site after a send; nil: nobody does
	LiveErr error     // why the live block is no good: it holds the executor's sends

	hand     bool   // the operator waits at a terminal: no executor's line leads to this process
	protocol string // the one git may use, "" for https; a test has its own
}

// The journal's lines about it. Head is the commit; Why names the item it
// landed with, or the reason. None has an Item: they say nothing about one.
const (
	EntryOwed        = "owed"    // main got Head, and the address must
	EntryHeld        = "held"    // Why landed, and Head, owed or sent before, holds it already
	EntrySending     = "sending" // by hand: PID and Born are the process that sends
	EntrySent        = "sent"
	EntrySendFailed  = "send_failed"
	EntrySendRefused = "send_refused"
	EntryAccepted    = "accepted" // By lets commit Head break a rule at a place: Why is RULE:PLACE
)

const (
	publicMain = "refs/heads/main"
	sendMost   = 6 // tries of one commit: the last is two hours and a half after the first
)

// sendCall bounds one git that talks to the address.
var sendCall = 2 * time.Minute

// sendAgain is how long the n-th failed try holds the next: 1, 4, 16, 64, 64 minutes.
func sendAgain(n int) time.Duration { return time.Minute << (2 * (min(n, 4) - 1)) }

// Debt is what the address does not have yet, and what it got last.
type Debt struct {
	Head, Item string // "": nothing
	Fails      int
	Refused    bool
	Why        string
	Next       time.Time // no try by itself before
	Sent       string
	SentAt     time.Time
	held       bool // by what the site said of the send before
}

func foldDebt(es []Entry) (d Debt) {
	for _, e := range es {
		switch {
		case e.Kind == EntryOwed:
			d = Debt{Head: e.Head, Item: e.Why, Sent: d.Sent, SentAt: d.SentAt}
		case e.Kind == EntrySent:
			d.Sent, d.SentAt = e.Head, e.At
			if e.Head == d.Head {
				d = Debt{Sent: d.Sent, SentAt: d.SentAt}
			}
		case e.Head != d.Head:
		case e.Kind == EntrySendFailed:
			d.Fails++
			d.Why, d.Next = e.Why, e.At.Add(sendAgain(d.Fails))
		case e.Kind == EntrySendRefused:
			d.Refused, d.Why = true, e.Why
		}
	}
	return d
}

// Owe notes that main got what a landing made of head. It comes before the
// brain hears of the landing: one cut short in between is landed again, and
// noted then.
func Owe(ctx context.Context, repo Repo, dir, item, head string, m Merge, now time.Time) error {
	sha := m.SHA
	if m.Done { // main has it since an earlier run, as it is or in a merge
		sha = head
		ref := "refs/lane-merge/" + item
		if second, _ := run(ctx, repo.Path, nil, "rev-parse", "--verify", "-q", ref+"^2"); second == head {
			merge, err := run(ctx, repo.Path, nil, "rev-parse", "--verify", "-q", ref+"^{commit}")
			if err != nil {
				return err
			}
			if in, err := ancestor(ctx, repo.Path, merge, m.Tip); err != nil {
				return err
			} else if in {
				sha = merge
			}
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	es, err := journalOf(dir).Read()
	if err != nil {
		return err
	}
	d := foldDebt(es)
	for _, has := range []string{d.Head, d.Sent} { // a newer main is noted or sent already
		if has == "" {
			continue
		}
		if in, err := ancestor(ctx, repo.Path, sha, has); err == nil && in {
			for _, e := range es {
				if (e.Kind == EntryOwed || e.Kind == EntryHeld) && e.Why == item && (e.Head == sha || e.Head == has) {
					return nil
				}
			}
			return journalOf(dir).Append(Entry{At: now, Kind: EntryHeld, Head: has, Why: item}) // or nobody tells the item what its send showed
		}
	}
	return journalOf(dir).Append(Entry{At: now, Kind: EntryOwed, Head: sha, Why: item})
}

// due says whether the executor tries now. The error says what holds a send
// until the operator acts.
func (p Publisher) due() (bool, error) {
	if p.LiveErr != nil {
		return false, p.LiveErr
	}
	es, err := journalOf(p.Dir).Read()
	d, l := foldDebt(es), foldLive(es)
	due := err == nil && d.waits() && !p.Now().Before(d.Next)
	if due && p.Live != nil && l.Holds() {
		if l.Verdict() {
			err = fmt.Errorf("%s landed and is not published: %s", d.Item, liveSays(p.Project, l))
		}
		return false, err
	}
	return due, err
}

func (p Publisher) held() error {
	why, err := Stopped(p.Dir)
	switch {
	case err != nil:
		return err
	case why != "":
		return errors.New("nothing is published, the lane is stopped: " + why)
	case p.Halted != nil && p.Halted():
		return errors.New("nothing is published: halted")
	}
	return nil
}

// maySend is held and what the files say of the address now.
func (p Publisher) maySend() error {
	if err := p.held(); err != nil || p.Allowed == nil {
		return err
	}
	if err := p.Allowed(); err != nil {
		return fmt.Errorf("nothing is published: %w", err)
	}
	return nil
}

// Send tries what is owed once, whatever came of it before, and says what
// main of the address has now. The error says what holds it, or why not.
// accept are the operator's words of now; those that name a hit are kept.
func (p Publisher) Send(ctx context.Context, accept ...Accept) (string, error) {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return "", err
	}
	lock, err := os.OpenFile(filepath.Join(p.Dir, "publish.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	defer unlock(lock)
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", fmt.Errorf("another process publishes %s now", p.Project)
	}
	j := journalOf(p.Dir)
	es, err := j.Read()
	if err != nil {
		return "", err
	}
	d := foldDebt(es)
	if d.Head == "" && len(accept) > 0 {
		return "", errors.New("nothing is owed, so nothing is accepted")
	} else if d.Head == "" {
		return "nothing is owed: " + d.last(), nil
	}
	if err := p.maySend(); err != nil {
		return "", err
	}
	if p.hand {
		pid := os.Getpid()
		if err := j.Append(Entry{At: p.Now(), Kind: EntrySending, Head: d.Head, PID: pid, Born: Born(pid), By: string(domain.PrincipalOperator)}); err != nil {
			return "", err
		}
	}
	tip, how, err := p.deliver(ctx, d.Head, accepted(es), accept)
	e := Entry{At: p.Now(), Kind: EntrySent, Head: d.Head, Why: how}
	var no *RefusedError
	switch {
	case err == nil:
		if err := p.sent(e, tip); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is published: main of its address is at %.12s%s", d.Item, d.Head, how), nil
	case ctx.Err() != nil: // a stop, not a failure: the next look tells what arrived
		return "", fmt.Errorf("the send of %.12s was stopped", d.Head)
	case errors.As(err, new(heldError)):
		return "", err
	case errors.As(err, &no):
		e.Kind, e.Why, d.Refused = EntrySendRefused, clip(no.Why), true
	default: // what GitHub or gh said is not ours, and the address stays out of the journal
		why := strings.NewReplacer(p.Address, "the address", filepath.Clean(os.TempDir())+"/", "").Replace(err.Error())
		e.Kind, e.Why = EntrySendFailed, gaterun.Line(clip(why))
		d.Fails++
	}
	d.Why = e.Why
	if err := j.Append(e); err != nil {
		return "", err
	}
	if no != nil {
		return "", &RefusedError{Why: d.owed(p.Project), List: no.List}
	}
	return "", errors.New(d.owed(p.Project))
}

// sent notes a send. With a live block it keeps what the site must say from
// now on, and that nobody waits any more for what was sent before.
func (p Publisher) sent(e Entry, tip string) error {
	j := journalOf(p.Dir)
	if p.Live == nil && p.LiveErr == nil {
		return j.Append(e)
	}
	was, err := LiveState(p.Dir)
	if err != nil {
		return err
	}
	e.Tip = tip
	if err := j.Append(e); err != nil || was.State == "" || was.Verdict() || was.Head == tip {
		return err
	}
	was.State = dlane.LiveOvertaken
	return j.Append(liveEntry(was, e.At))
}

// ByHand is Send from the operator's terminal. A stop and a halt end it while it runs, and
// the journal names its process, so a hard halt finds one that hangs.
func (p Publisher) ByHand(ctx context.Context, accept ...Accept) (string, error) {
	p.hand = true
	ctx, done := untilStopped(ctx, func() bool { return p.held() != nil })
	defer done()
	said, err := p.Send(ctx, accept...)
	if why := p.held(); err != nil && why != nil && context.Cause(ctx) == errStopped {
		err = fmt.Errorf("%w: %w", err, why)
	}
	return said, err
}

// byHand is the newest send from a terminal, nil for none.
func byHand(es []Entry) *Entry {
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Kind == EntrySending {
			return &es[i]
		}
	}
	return nil
}

type heldError struct{ error }

// deliver takes sha to main of the address and says where that is now, or why
// it did not. All of it runs
// from a throwaway repository: the project's own config, hooks, tags and refs
// play no part, and it gets nothing back.
func (p Publisher) deliver(ctx context.Context, sha string, was []*Accept, accept []Accept) (now, how string, err error) {
	if !domain.IsSHA(sha) {
		return "", "", refused("%q is not a commit id", sha)
	}
	tip, err := p.Repo.tip(ctx)
	if err != nil {
		return "", "", err
	}
	if in, err := ancestor(ctx, p.Repo.Path, sha, tip); err != nil {
		return "", "", err
	} else if !in {
		return "", "", refused("%s does not hold it any more", p.Repo.Main)
	}
	tmp, err := os.MkdirTemp("", "ultron-publish-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "scratch")
	if err := p.Repo.scratch(ctx, dir); err != nil {
		return "", "", err
	}
	at, err := p.remoteMain(ctx, dir)
	if err != nil {
		return "", "", err
	}
	if at != "" {
		if _, err := run(ctx, dir, nil, "cat-file", "-e", at+"^{commit}"); exitCode(err) > 0 {
			return "", "", refused("main of the address is at %.12s, which is not in %s: somebody else pushed there. Take it into %s by hand; it is never forced", at, p.Repo.Main, p.Repo.Main)
		} else if err != nil {
			return "", "", err
		}
		if has, err := ancestor(ctx, dir, sha, at); err != nil {
			return "", "", err
		} else if has {
			return at, ", as it was already", nil
		}
		if ff, err := ancestor(ctx, dir, at, sha); err != nil {
			return "", "", err
		} else if !ff {
			return "", "", refused("main of the address is at %.12s, which this commit does not follow; it is never forced", at)
		}
	}
	if err := p.scan(ctx, dir, at, sha, was, accept); err != nil {
		return "", "", err
	}
	if err := p.maySend(); err != nil { // the scan took its time
		return "", "", heldError{err}
	}
	_, err = p.git(ctx, dir, "push", "--porcelain", "--no-verify", "--no-follow-tags", "--recurse-submodules=no", p.Address, sha+":"+publicMain)
	return sha, "", err
}

// remoteMain is where main of the address is, "" when it has none.
func (p Publisher) remoteMain(ctx context.Context, dir string) (string, error) {
	out, err := p.git(ctx, dir, "ls-remote", "--refs", p.Address, publicMain)
	if err != nil {
		return "", err
	}
	for l := range strings.Lines(out) {
		if sha, ref, _ := strings.Cut(strings.TrimSpace(l), "\t"); ref == publicMain {
			if !domain.IsSHA(sha) {
				return "", errors.New("the address does not answer as git does")
			}
			return sha, nil
		}
	}
	return "", nil
}

// git talks to the address. Its environment is made from nothing, its home
// is the throwaway folder, so no .netrc and no config of the operator's is read, and it
// follows no redirect: a renamed repository may be anybody's.
func (p Publisher) git(ctx context.Context, dir string, args ...string) (string, error) {
	helper := ""
	if p.Helper != nil {
		var err error
		if helper, err = p.Helper(); err != nil {
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, sendCall)
	defer cancel()
	cmd, err := card.PrivateGit(ctx, dir, or(p.protocol, "https"), slices.Concat([]string{"-c", "http.followRedirects=false",
		"-c", "credential.interactive=false", "-c", "credential.helper=", "-c", "credential.helper=" + helper}, args)...)
	if err != nil {
		return "", err
	}
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + dir, "LC_ALL=C", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	var out strings.Builder
	var errs tail
	cmd.Env, cmd.Stdout, cmd.Stderr = env, &out, &errs
	// git's https is a child of its own: the whole group ends.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	switch {
	case err == nil:
		return out.String(), nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("the address did not answer in %s", sendCall)
	case args[0] == "push": // --porcelain has the reason on stdout
		return "", fmt.Errorf("git push: %w: %s %s", err, end(oneLine(out.String(), 1000), 200), errs.String())
	}
	return "", fmt.Errorf("git %s: %w: %s", args[0], err, errs.String())
}

// scan reads what the address would get that it does not have: at.. sha, or
// all of sha's history when it has nothing. What it has is public already.
// Only the hits the operator accepted are passed over.
func (p Publisher) scan(ctx context.Context, dir, at, sha string, was []*Accept, accept []Accept) error {
	revs := sha
	if at != "" {
		revs = at + ".." + sha
	}
	login := ""
	if p.Repo.Login != nil {
		var err error
		if login, err = p.Repo.Login(); err != nil {
			return fmt.Errorf("the lane's login, which nothing public may hold: %w", err)
		}
	}
	links, err := p.known(ctx, at)
	if err != nil {
		return err
	}
	s := secretScan{login: loginForms(login), mac: NewMachine(p.Home, p.User), own: p.Repo.ownWords, accepted: was, links: links}
	for i := range accept {
		s.accepted = append(s.accepted, &accept[i])
	}
	if err := s.run(ctx, dir, revs); err != nil {
		return err
	}
	for _, a := range accept {
		if !a.found { // a slip, or a word for something the operator was not shown
			return heldError{fmt.Errorf("nothing is sent and nothing is accepted: no hit in what is to be sent is %s", a)}
		}
	}
	for _, a := range accept {
		if err := journalOf(p.Dir).Append(Entry{At: p.Now(), Kind: EntryAccepted, Head: a.Commit, Why: a.Rule + ":" + a.Place, By: string(domain.PrincipalOperator)}); err != nil {
			return heldError{err}
		}
	}
	if len(s.hits) > 0 {
		return toOperator(p.Project, s.hits, s.over)
	}
	return nil
}

// known are the addresses that need no word of the operator's: those in the files at has,
// public already, and those code opened for an item. Never those of what is to
// be sent, for a link he committed by hand would then excuse itself.
func (p Publisher) known(ctx context.Context, at string) (links []string, err error) {
	if at != "" {
		if links, err = p.Repo.spelled(ctx, at); err != nil {
			return nil, err
		}
	}
	lists, err := os.ReadDir(filepath.Join(p.Dir, research.Dir))
	if errors.Is(err, fs.ErrNotExist) {
		return links, nil
	}
	for _, l := range lists {
		// One that does not read lets nothing through: its links are asked about.
		if f, err := research.Read(p.Dir, strings.TrimSuffix(l.Name(), ".json")); err == nil {
			links = append(links, opened(f)...)
		}
	}
	return links, err
}

var (
	envFile   = regexp.MustCompile(`^(.*\.env|\.env\..+|\.envrc)$`)
	envSample = regexp.MustCompile(`\.(example|sample|template|dist)$`)
	inWord    = regexp.MustCompile(`[a-z0-9_]`)

	privateV4 = regexp.MustCompile(`(?:^|[^\w.])((?:10\.\d{1,3}|192\.168|169\.254|172\.(?:1[6-9]|2\d|3[01])|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7]))\.\d{1,3}\.\d{1,3})(?:$|[^\w.]|\.(?:$|\W))`)
	privateV6 = regexp.MustCompile(`(?i)(?:^|[^\w:.])((?:f[cd][0-9a-f]{2}|fe80)(?::[0-9a-f]{0,4}){2,7})(?:$|[^\w:])`)
	tailnet   = regexp.MustCompile(`(?i)[a-z0-9]\.ts\.net\b`)
)

// Machine is what tells this Mac from another, in small letters.
type Machine struct{ home, user string }

// NewMachine is the Mac where home is user's folder.
func NewMachine(home, user string) *Machine {
	return &Machine{home: strings.ToLower(filepath.Clean(home)), user: strings.ToLower(user)}
}

// leak is what of this Mac or its network a line holds.
type leak struct{ rule, what string }

func (m Machine) names(line string) (all []leak) {
	l := strings.NewReplacer("%2f", "/", `\/`, "/").Replace(strings.ToLower(line))
	for _, home := range []string{m.home, strings.ReplaceAll(m.home, "/", "-")} { // the second as Claude names a folder
		if len(home) > 1 && holdsWord(l, home, func(string) bool { return true }) {
			all = append(all, leak{"home", "a path of this Mac (home)"})
			break
		}
	}
	if m.user != "" && holdsWord(l, m.user, func(before string) bool { return inPath(before) && !strings.HasSuffix(before+m.user, m.home) }) {
		all = append(all, leak{"user-name", "a path of this Mac (user name)"})
	}
	if !isText(line) { // an image's bytes make an address sooner or later
		return all
	}
	if privateAddress(line) {
		all = append(all, leak{"private-address", "a private address"})
	}
	if tailnet.MatchString(line) {
		all = append(all, leak{"tailnet", "a private address (tailnet)"})
	}
	return all
}

func privateAddress(line string) bool {
	for _, re := range []*regexp.Regexp{privateV4, privateV6} {
		for _, f := range re.FindAllStringSubmatch(line, -1) {
			_, err := netip.ParseAddr(f[1])
			if err == nil && !strings.HasSuffix(f[1], ".0.0") { // the name of the whole range
				return true
			}
		}
	}
	return false
}

// holdsWord looks for w in l as a whole word, behind something before takes.
func holdsWord(l, w string, before func(string) bool) bool {
	for at := 0; ; {
		i := strings.Index(l[at:], w)
		if i < 0 {
			return false
		}
		i, at = at+i, at+i+1
		if after := l[i+len(w):]; (after == "" || !inWord.MatchString(after[:1])) && before(l[:i]) {
			return true
		}
	}
}

// inPath says whether what comes before a user's name makes a path from the
// root of it. Behind a site's name it is a handle, and public.
func inPath(before string) bool {
	if strings.HasSuffix(before, "~") {
		return true
	}
	if !strings.HasSuffix(before, "/") {
		return false
	}
	p := before[strings.LastIndexAny(before, " \t\"'`<>()[]{}=,;:")+1:]
	return strings.HasPrefix(p, "/") && (!strings.HasPrefix(p, "//") || strings.HasPrefix(p, "///"))
}

// last is what the address got last.
func (d Debt) last() string {
	if d.Sent == "" {
		return "nothing was ever published"
	}
	return fmt.Sprintf("%.12s was published %s", d.Sent, d.SentAt.UTC().Format("01-02 15:04Z"))
}

func (d Debt) owed(project string) string {
	s := fmt.Sprintf("%s landed and is not published (%.12s)", d.Item, d.Head)
	switch {
	case d.held:
		return s + ", it is held by what is live"
	case d.Refused:
		return s + ", refused: " + d.Why
	case d.Fails >= sendMost:
		return fmt.Sprintf("%s, %d tries failed and no more come by themselves (ultron lane publish %s): %s", s, d.Fails, project, d.Why)
	case d.Fails > 0:
		return fmt.Sprintf("%s, try %d of %d failed: %s", s, d.Fails, sendMost, d.Why)
	}
	return s + ", its first try comes"
}

// PublishStatus is what the address has and what it is owed, from the
// journal in dir alone. live is whether the project has a live block: with
// none no verdict holds a send.
func PublishStatus(project, dir string, live bool) (string, error) {
	es, err := journalOf(dir).Read()
	if err != nil {
		return "", err
	}
	d, l := foldDebt(es), foldLive(es)
	d.held = live && l.Verdict() && l.Holds()
	s := "  publish: " + d.last()
	if d.Head != "" {
		s += " · " + d.owed(project)
	}
	return told(s), nil
}

// publish sends what is owed when its time has come. What fails is said and
// holds nothing else up.
func (r Runner) publish(ctx context.Context) {
	if r.Publish == nil {
		return
	}
	due, err := r.Publish.due()
	if err == nil && due {
		if err = r.Publish.held(); err != nil {
			return // Next says it
		}
		sctx, done := r.untilStopped(ctx)
		defer done()
		defer r.awake(r.Awake)()
		var said string
		if said, err = r.Publish.Send(sctx); err == nil {
			r.say("%s", said)
		}
	}
	if err != nil {
		r.idle("%v", err)
	}
}

// GHLogin is a credential helper that asks the person's own gh for the
// login, which it hands to the one git that runs it, through a pipe. home is
// his: git's is another.
func GHLogin(home string) (string, error) {
	gh, err := exec.LookPath("gh")
	if err != nil || !filepath.IsAbs(gh) { // launchd's PATH has no Homebrew
		for _, gh = range []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh", ""} {
			if gh != "" && exists(gh) {
				break
			}
		}
	}
	if gh == "" {
		return "", errors.New("the login comes from gh, which is not on this Mac")
	}
	return "!HOME=" + quote(home) + " GH_PROMPT_DISABLED=1 GH_NO_UPDATE_NOTIFIER=1 " + quote(gh) + " auth git-credential", nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
