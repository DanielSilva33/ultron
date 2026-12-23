package lane

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// secretIn looks for a credential in what base..head adds: every commit's
// message, signature, paths and added lines, so one that a later commit
// removed counts too. A binary file is read as text is. login is the lane's
// own token, "" for none; r.Public, when set, adds what the public may not see.
// links are the addresses no rule guesses at.
func (r Repo) secretIn(ctx context.Context, dir, base, head, login string, links ...string) ([]hit, error) {
	s := secretScan{login: loginForms(login), mac: r.Public, own: r.ownWords, links: links}
	err := s.run(ctx, dir, base+".."+head)
	return s.hits, err
}

// run is the scan of the commits revs names: each as git stores it, then what
// it changes.
func (s *secretScan) run(ctx context.Context, dir, revs string) error {
	for _, f := range s.login {
		s.longest = max(s.longest, len(f))
	}
	if err := rawCommits(ctx, dir, revs, s.commitText); err != nil {
		return err
	}
	empty, err := emptyFolders(ctx, dir, revs)
	if err != nil {
		return err
	}
	for _, sha := range empty {
		s.commit = sha
		s.found("empty-folder", placeCommit, "it adds an empty folder, which git shows to nobody (empty-folder)")
	}
	ctx, cancel := context.WithTimeout(ctx, gitCall)
	defer cancel()
	cmd, err := card.PrivateGit(ctx, dir, "file", "log", "-p", "-U0", "--text", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--diff-merges=first-parent", "--format=%x00%H", revs)
	if err != nil {
		return err
	}
	var errs tail
	cmd.Stdout, cmd.Stderr = s, &errs
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git log: %w: %s", err, errs.String())
	}
	s.line(s.rest)
	return nil
}

// lineMax bounds what is held of one line; a longer one is read in parts,
// each with the end of the one before it: a key lies whole in one of them.
var lineMax = 1 << 20

const overlap = 4 << 10

// cutAt is where to cut b near i, before it: behind a separator, so no digest
// is read by half, or else where a character starts.
func cutAt(b []byte, i int) int {
	if j := bytes.LastIndexAny(b[i-overlap/4:i], ",;{}"); j >= 0 {
		return i - overlap/4 + j + 1
	}
	for j := i; j > i-utf8.UTFMax; j-- {
		if utf8.RuneStart(b[j]) {
			return j
		}
	}
	return i
}

// digest is a lockfile's or an image's: random, and public.
var digest = regexp.MustCompile(`"integrity": "sha[0-9]+-[A-Za-z0-9+/=]+"|\bsha256:[0-9a-f]{64}\b`)

type secretScan struct {
	rest         []byte
	again        int // bytes of the line that its last part had too
	commit, file string
	login        []string
	longest      int
	mac          *Machine                    // nil: what lands stays here
	own          func(message string) string // it, without the lane's own trailer
	links        []string                    // code opened them, or they are in main (at a take) or public (at a send)
	top          bool                        // the next added line is its file's first
	env          bool                        // the last line named an environment file
	place        string                      // the file as a hit names it
	names        int                         // files of the commit so far
	joined       string                      // the end of what the commit adds, letters and digits only

	accepted []*Accept
	hits     []hit
	at       map[string]int // of each in hits
	over     bool           // there were more
}

func (s *secretScan) Write(p []byte) (int, error) {
	s.rest = append(s.rest, p...)
	for {
		i := bytes.IndexByte(s.rest, '\n')
		if i < 0 && len(s.rest) > lineMax {
			i = cutAt(s.rest, lineMax)
			from := cutAt(s.rest, i-overlap)
			s.line(s.rest[:i])
			s.again = i - from
			s.rest = append(s.rest[:1:1], s.rest[from:]...) // an added line stays one, a removed one too
			continue
		}
		if i < 0 {
			return len(p), nil
		}
		s.line(s.rest[:i])
		s.rest, s.again = s.rest[i+1:], 0
	}
}

// commitText reads what is no file: the message, and what of the headers a
// reader does not see.
func (s *secretScan) commitText(sha string, raw []byte) error {
	s.commit, s.joined = sha, ""
	if rule, what := unseen(raw); rule != "" {
		s.found(rule, placeCommit, fmt.Sprintf("it %s (%s)", what, rule))
	}
	for l := range strings.SplitSeq(signature(raw), "\n") {
		if l = strings.TrimPrefix(l, " "); !signatureMark.MatchString(l) {
			s.text(l, "its signature", placeSignature, !signatureLine.MatchString(l))
		}
	}
	s.joined = ""
	_, message := splitCommit(raw)
	for l := range strings.SplitSeq(s.own(string(message)), "\n") {
		s.text(l, "its message", placeMessage, true)
	}
	return nil
}

var (
	signatureMark = regexp.MustCompile(`^-----(BEGIN|END) (PGP SIGNATURE|PGP MESSAGE|SSH SIGNATURE|SIGNED MESSAGE)-----$`)
	signatureLine = regexp.MustCompile(`^[A-Za-z0-9+/=]{1,76}$`)
)

func (s *secretScan) line(b []byte) {
	l := string(b)
	if s.env && s.mac != nil && !strings.HasPrefix(l, "deleted file mode ") {
		s.found(ruleEnv, s.place, name(s.file)+" is an environment file (env-file)")
	}
	s.env = false
	switch {
	case strings.HasPrefix(l, "\x00"):
		s.commit, s.joined, s.names = l[1:], "", 0
	case strings.HasPrefix(l, "diff --git "): // the one line an empty file has
		l = l[len("diff --git "):]
		l = l[(len(l)+1)/2:] // the name comes twice
		s.file, s.joined = strings.Replace(l, "b/", "", 1), ""
		if plain, err := strconv.Unquote(s.file); err == nil && s.file[0] == '"' { // git's way with a name that is not ASCII
			s.file = plain
		}
		base := strings.ToLower(path.Base(s.file))
		s.env = envFile.MatchString(base) && !envSample.MatchString(base)
		s.names++
		s.place = placeOf(s.file)
		if s.text(s.file, nameOf, placeName+strconv.Itoa(s.names), true) {
			s.place = placeFile + strconv.Itoa(s.names) // not the name's: a word for that one lets nothing in the file out
			s.file = s.place
		}
	case strings.HasPrefix(l, "@@ "):
		s.top = firstLine.MatchString(l)
	case strings.HasPrefix(l, "+"):
		if s.top { // the mark of a text's encoding is no hidden one there
			l, s.top = "+"+strings.TrimPrefix(l[1:], "\ufeff"), false
		}
		s.text(l[1:], name(s.file), s.place, true)
	}
}

// firstLine is the head of a hunk that adds a file's first line.
var firstLine = regexp.MustCompile(`^@@ -\S+ \+1(,\d+)? @@`)

const nameOf = "a file's name"

// text judges one line of what at names, and says whether a rule flags it.
// guess: a random-looking word in it counts as well.
func (s *secretScan) text(l, at, place string, guess bool) (flagged bool) {
	how := "holds what reads like a secret"
	if at == nameOf {
		how = "reads like a secret"
	}
	s.joined = s.joined[max(0, len(s.joined)-s.longest):] + alnum(l[min(s.again, len(l)):])
	if slices.ContainsFunc(s.login, func(f string) bool { return strings.Contains(s.joined, f) }) {
		s.found(ruleLogin, place, at+" holds the lane's login")
		s.joined, flagged = "", true
	}
	read := digest.ReplaceAllString(words(l), "")
	for _, rule := range scanner.DocRules(read) {
		if slices.Contains(guesses, rule) && !(guess && isText(l) && slices.Contains(scanner.DocRules(unlinked(read, s.links)), rule)) {
			continue
		}
		s.found(rule, place, fmt.Sprintf("%s %s (%s)", at, how, rule))
		flagged = true
	}
	if s.mac != nil {
		if isText(l) && hides(l) {
			s.found(ruleHidden, place, at+" holds a character that shows nothing ("+ruleHidden+")")
			flagged = true
		}
		for _, m := range s.mac.names(l) {
			s.found(m.rule, place, at+" holds "+m.what)
			flagged = true
		}
	}
	return flagged
}

// guesses are the scanner's rules that know no key by its name, and come
// last. In the bytes of an image they are wrong: 1 file in 6 of macOS's own.
var guesses = []string{"uuid", "hex", "entropy"}

// keyForm is the rule that knows a key in s by its form, "" for none.
func keyForm(s string) string {
	for _, rule := range scanner.DocRules(s) {
		if !slices.Contains(guesses, rule) {
			return rule
		}
	}
	return ""
}

var anAddress = regexp.MustCompile(`(?i)` + webLink)

// unlinked is l without these addresses. Only a whole one goes, but for the
// marks of the text behind it: what is written on to one is judged with it.
func unlinked(l string, links []string) string {
	return anAddress.ReplaceAllStringFunc(l, func(found string) string {
		end := len(found)
		if i := strings.IndexFunc(found, unicode.IsSpace); i > 0 {
			end = i
		}
		for ; end > 0; end-- {
			if slices.Contains(links, strings.ReplaceAll(found[:end], `\/`, "/")) {
				return " " + found[end:]
			}
			if !strings.ContainsRune(endMarks, rune(found[end-1])) {
				break
			}
		}
		return found
	})
}

// hides says whether l has a character that shows nothing: a run of those can
// spell a text no reader sees. What draws an emoji, or joins two, is none.
func hides(l string) bool {
	if strings.IndexFunc(l, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		return false
	}
	rs := []rune(l)
	at := func(i int) rune {
		if i < 0 || i >= len(rs) {
			return ' '
		}
		return rs[i]
	}
	for i, r := range rs {
		before := at(i - 1)
		switch {
		case scanner.Control(r) || !domain.UnsafeRune(r):
		case (r == '\ufe0e' || r == '\ufe0f') && !unicode.IsLetter(before) && !unicode.IsSpace(before) && !domain.UnsafeRune(before):
		case r == '\u200d' && (before == '\ufe0f' || unicode.In(before, unicode.So, unicode.Sk)) && unicode.Is(unicode.So, at(i+1)):
		default:
			return true
		}
	}
	return false
}

func isText(l string) bool { return utf8.ValidString(l) && strings.IndexByte(l, 0) < 0 }

// words is l with a space for each byte that is no text: across those, an
// image would sooner or later read like a password in an address.
func words(l string) string {
	return strings.Map(func(r rune) rune {
		if scanner.Control(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(l, " "))
}

// loginForms are the ways a head may spell the lane's login: as it is, and as
// base64 from each of the three places a byte can have. Letters and digits
// only, as what is searched, so quotes and line ends between two pieces and
// the two alphabets of base64 make no difference.
func loginForms(login string) []string {
	if login == "" {
		return nil
	}
	forms := []string{alnum(login)}
	for before, skip := range []int{0, 2, 3} { // the characters a byte before it changes
		b := strings.Repeat("x", before) + login
		forms = append(forms, alnum(base64.StdEncoding.EncodeToString([]byte(b))[skip:len(b)*8/6]))
	}
	return forms
}

func alnum(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
			return r
		}
		return -1
	}, s)
}
