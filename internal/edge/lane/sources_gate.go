package lane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge/research"
)

// webLink finds an address in a text file, in a JSON string with escaped
// slashes too. It is git grep's pattern and Go's.
const webLink = `https?:(\\?/){2}(\\/|[^][:space:]"'<>` + "`" + `\\{}|^[])+`

var webLinkRE = regexp.MustCompile(`(?i)^https?:(\\?/){2}`)

// strayLinks says which web addresses of head are neither in the item's
// checked list nor in main. It asks when the item says it touches a research
// path, and when head does. It is for the slip and the invented link: an
// address a writer hides in pieces is the reviewer's to find.
func (r Runner) strayLinks(ctx context.Context, it api.ItemDetail, head string) (red string, err error) {
	if len(r.Research.Paths) == 0 {
		return "", nil
	}
	main := "refs/heads/" + r.Repo.Main
	base, err := run(ctx, r.Repo.Path, nil, "merge-base", main, head)
	if err != nil {
		return "", err
	}
	said := r.Research.sources(it.Touches)
	if !said {
		out, err := run(ctx, r.Repo.Path, nil, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", base, head)
		if err != nil || !r.Research.sources(strings.Split(out, "\x00")) {
			return "", err
		}
	}
	allowed := map[string]bool{}
	f, err := research.Read(r.Dir, it.ID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for _, l := range f.Links {
		allowed[research.Key(l.Address())], allowed[research.Key(l.FinalURL)] = true, true
	}
	was, err := r.Repo.webLinks(ctx, main, base) // main may have dropped one the head still has
	if err != nil {
		return "", err
	}
	for _, l := range was {
		allowed[research.Key(l)] = true
	}
	now, err := r.Repo.webLinks(ctx, head)
	if err != nil {
		return "", err
	}
	var stray []string
	for _, l := range now {
		if !allowed[research.Key(l)] && !allowed[research.Key(bare(l))] && !noSite(l) {
			stray = append(stray, name(l))
		}
	}
	if len(stray) == 0 {
		dark, err := r.Repo.dark(ctx, base, main, head)
		if err != nil || len(dark) == 0 {
			return "", err
		}
		return fmt.Sprintf("the head was refused: git takes %s for no text, so no review sees what it says or links to: write it in UTF-8 with no NUL, or leave it out", few(dark)), nil
	}
	red = "the head was refused: nobody opened a link it adds, it is neither in the checked list nor in main: " + few(stray)
	if !said {
		red += ". The item does not say it touches " + strings.Join(r.Research.Paths, " or ") + ", so nobody looks for its links: take them out, or end blocked and ask for that touch"
	}
	return red, nil
}

// few is the first three of names, and how many follow.
func few(names []string) string {
	const most = 3
	if n := len(names) - most; n > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), n)
	}
	return strings.Join(names, ", ")
}

// dark are the files head adds or changes that git diff shows as "Binary
// files differ" and that are no picture, font, PDF or video: UTF-16 is one,
// and no address is found in it. What is no text in base or in main may stay:
// a head that merged main in still counts from base, for it is written again.
func (r Repo) dark(ctx context.Context, base, main, head string) ([]string, error) {
	now, err := r.binaries(ctx, base, head)
	now = slices.DeleteFunc(now, func(p string) bool {
		ext := strings.TrimPrefix(strings.ToLower(path.Ext(p)), ".")
		return slices.Contains(pictures, ext) || slices.Contains([]string{"pdf", "mp4", "webm", "mov"}, ext)
	})
	if err != nil || len(now) == 0 {
		return nil, err
	}
	const nothing = "4b825dc642cb6eb9a060e54bf8d69288fbee4904" // git's empty tree
	var was, out []string
	for _, rev := range []string{base, main} {
		had, err := r.binaries(ctx, nothing, rev, now...)
		if err != nil {
			return nil, err
		}
		was = append(was, had...)
	}
	for _, p := range now {
		if !slices.Contains(was, p) {
			out = append(out, name(p))
		}
	}
	return out, nil
}

// binaries are the paths, of these or of all, that differ between two trees,
// are in the second one, and are no text to git.
func (r Repo) binaries(ctx context.Context, from, to string, paths ...string) (out []string, err error) {
	said, err := run(ctx, r.Path, nil, append([]string{"diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", "--diff-filter=AMT", from, to, "--"}, paths...)...)
	for l := range strings.SplitSeq(said, "\x00") {
		if p, ok := strings.CutPrefix(l, "-\t-\t"); ok {
			out = append(out, p)
		}
	}
	return out, err
}

// pictures and fonts, by the end of their names.
var pictures = []string{"png", "jpg", "jpeg", "gif", "webp", "avif", "ico", "woff", "woff2", "ttf", "otf", "eot"}

// notRead are the files whose bytes are no text, or whose addresses are asked
// about elsewhere. Every other file is read, whatever git takes it for: one
// NUL makes it binary, and a reviewer's git diff then shows nothing of it.
var notRead = func() []string {
	specs := []string{":(exclude,glob)**/" + packageLock, ":(exclude,glob)**/" + shrinkwrap}
	for _, ext := range pictures {
		specs = append(specs, ":(exclude,glob,icase)**/*."+ext)
	}
	return specs
}()

// webLinks are the addresses in the files of these commits, each once.
func (r Repo) webLinks(ctx context.Context, revs ...string) ([]string, error) {
	args := append([]string{"grep", "-h", "-o", "-a", "-i", "-E", "-e", webLink}, revs...)
	// By byte: in a UTF-8 locale one that is no UTF-8 ends git's look at its line.
	// notRead are patterns, and to run every path is a name: grep would find nothing.
	out, err := run(ctx, r.Path, []string{"LC_ALL=C", "GIT_LITERAL_PATHSPECS=0"}, append(append(args, "--", ":/"), notRead...)...)
	if exitCode(err) == 1 { // none
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var links []string
	for _, l := range strings.Split(out, "\n") {
		if i := strings.IndexFunc(l, unicode.IsSpace); i > 0 { // C knows only ASCII's
			l = l[:i]
		}
		if webLinkRE.MatchString(l) {
			links = append(links, strings.ReplaceAll(l, `\/`, "/"))
		}
	}
	slices.Sort(links)
	return slices.Compact(links), nil
}

// endMarks may end an address, and more often end the text around it.
const endMarks = ".,;:!?)*_"

// bare is l without the marks of the text around it.
func bare(l string) string { return strings.TrimRight(l, endMarks) }

// spelled are the addresses in these commits, with and without the marks
// behind them.
func (r Repo) spelled(ctx context.Context, revs ...string) ([]string, error) {
	links, err := r.webLinks(ctx, revs...)
	for _, l := range slices.Clone(links) {
		links = append(links, bare(l))
	}
	return links, err
}

// itemLinks are the addresses in the item's newest head, with and without
// the marks behind them. An item with no head yet has none.
func (r Repo) itemLinks(ctx context.Context, item string) ([]string, error) {
	head, err := run(ctx, r.Path, nil, "rev-parse", "--verify", "-q", Ref(item)+"^{commit}")
	if exitCode(err) == 1 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r.spelled(ctx, head)
}

// listed are the addresses of the item's checked list, none without one.
func (r Runner) listed(item string) (links []string, err error) {
	if len(r.Research.Paths) == 0 {
		return nil, nil
	}
	f, err := research.Read(r.Dir, item)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return opened(f), err
}

// opened are the addresses of a checked list: as named, and where each one led.
func opened(f research.File) (links []string) {
	for _, l := range f.Links {
		links = append(links, l.URL, l.FinalURL)
	}
	return links
}

// noSite says whether l leads to no page: this machine, a name kept for
// examples, or the name of an XML vocabulary.
func noSite(l string) bool {
	if strings.HasPrefix(l, "http://www.w3.org/") {
		return true
	}
	u, err := url.Parse(strings.TrimRight(l, "$")) // of a template's ${id}
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || h == "127.0.0.1" {
		return true
	}
	for _, d := range []string{"example.com", "example.org", "example.net", "example", "test", "invalid"} {
		if strings.HasSuffix("."+h, "."+d) {
			return true
		}
	}
	return false
}
