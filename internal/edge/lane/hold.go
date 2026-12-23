package lane

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// DefaultHold are the paths whose change waits for the operator: the gate
// itself, the brief of later workers, what a build installs or runs, and what
// an agent, an editor, git or compose loads by itself from a checkout. This is the one
// list; a caller adds to it only. "dir/**" is a folder at the top, "**/dir/**"
// one anywhere, "**/name" a name anywhere ("*" as in path.Match), "file#key"
// one top-level key of a JSON file.
var DefaultHold = append(slices.Concat(hostHold, archiveHold), "scripts/**", "docs/SPEC.md",
	"**/*compose*.yaml", "**/*compose*.yml", "**/*Dockerfile*", "**/.dockerignore", "docker/**", "**/.env*",
	"**/*.config.*", "**/binding.gyp", "**/node_modules/**", "**/.vscode/**", "**/.cursor/**", "**/.devcontainer/**",
	"**/.claude/**", "**/.mcp.json", "**/CLAUDE*.md", "**/AGENTS*.md",
	"**/.gitmodules", "**/.gitattributes", "**/.npmrc",
	"**/package-lock.json", "**/npm-shrinkwrap.json", "**/pnpm-lock.yaml", "**/*.lock", "**/*.lockb", "**/go.sum",
	"**/package.json#scripts", "**/package.json#packageManager", "**/package.json#dependencies", "**/package.json#devDependencies",
	"**/package.json#optionalDependencies", "**/package.json#peerDependencies", "**/package.json#overrides")

// hostHold is what makes GitHub or Vercel run something of a commit it is
// sent: there no fence is around it, and it has the host's token.
// What a build of a static site puts in the page is not here: it runs in the
// visitor's browser, and review reads it.
var hostHold = []string{
	// GitHub: workflows, their own actions, Dependabot, Copilot's setup steps;
	// an action elsewhere, which a workflow that is there may use; a codespace.
	".github/**", "**/action.yml", "**/action.yaml", "**/.devcontainer.json",
	// Vercel's config, now.json its older name: install and build commands,
	// crons, rewrites. In .ts and .js it is a program the build runs.
	"**/vercel.json", "**/vercel.toml", "**/vercel.*js", "**/vercel.*ts", "**/now.json",
	// A ready build output, functions included, and what a build does not see.
	"**/.vercel/**", "**/.vercelignore",
	// Each file of api/ at the top of a project is a function. The other two
	// run before every request: proxy is the name Next 16 gave middleware.
	"api/**", "**/middleware.*", "**/proxy.*",
	// A tool's own config, loaded in the build: .postcssrc.js, .babelrc, and
	// .yarnrc.yml, whose yarnPath is a program. The two keys are the same.
	"**/.*rc", "**/.*rc.*", "**/package.json#postcss", "**/package.json#babel",
	// Code an installer runs or puts into a package, and which packages may.
	"**/.pnpmfile.*", "**/.yarn/**", "**/patches/**", "**/pnpm-workspace.yaml", "**/bunfig.toml",
	"**/package.json#pnpm", "**/package.json#resolutions", "**/package.json#trustedDependencies", "**/package.json#workspaces",
	// Where git takes large files from.
	"**/.lfsconfig",
}

// Change is one held path of a head. New are the names a JSON key gained.
type Change struct {
	Path, Key, Added, Removed string
	New                       []string
}

// disk writes a path as a Mac's disk compares it: there Scripts/x, and
// \u017fcripts/x too, open scripts/x.
func disk(s string) string { return cases.Fold().String(norm.NFC.String(s)) }

// lower folds the case of ASCII letters alone.
func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, s)
}

// holds reports whether pattern covers p. alias: only for a disk that folds
// more than ASCII case, so p is another name of a held path.
func holds(pattern, p string) (held, alias bool) {
	if covers(lower(pattern), lower(p)) {
		return true, false
	}
	alias = covers(disk(pattern), disk(p))
	return alias, alias
}

func covers(pattern, p string) bool {
	dir, folder := strings.CutSuffix(pattern, "/**")
	name, anywhere := strings.CutPrefix(dir, "**/")
	switch {
	case folder && anywhere:
		return strings.Contains("/"+p+"/", "/"+name+"/")
	case folder:
		return strings.HasPrefix(p+"/", dir+"/")
	case anywhere:
		ok, err := path.Match(name, path.Base(p))
		return ok || err != nil // a pattern nobody can read holds everything
	}
	return p == pattern
}

// Held lists what main gains by m under the hold patterns. It compares main's
// tip with what lands, never a merge base: two histories can have several.
// A path that is another name of a held one is refused with a StopError.
func (r Repo) Held(ctx context.Context, m Merge, hold []string) ([]Change, error) {
	out, err := run(ctx, r.Path, nil, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv",
		"--ignore-submodules=none", m.Tip, m.SHA)
	if err != nil {
		return nil, err
	}
	links, err := r.linksOf(ctx, m.SHA)
	if err != nil {
		return nil, err
	}
	archives, err := links.archives(ctx)
	if err != nil {
		return nil, err
	}
	var held []Change
	for _, l := range strings.Split(strings.TrimRight(out, "\x00"), "\x00") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 {
			continue
		}
		at := r.once() // for this path alone: a head may bring in more than fits in memory
		for _, h := range hold {
			pattern, key, keyed := strings.Cut(h, "#")
			ok, alias := holds(pattern, f[2])
			if !ok {
				continue
			}
			if alias {
				return nil, &StopError{Why: fmt.Sprintf("the path %s opens one held by %s on a disk that folds case", name(f[2]), h)}
			}
			c := Change{Path: f[2], Key: key, Added: f[0], Removed: f[1]}
			if keyed {
				was, err := at.jsonKey(ctx, m.Tip, f[2], key)
				if err != nil {
					return nil, err
				}
				is, err := at.jsonKey(ctx, m.SHA, f[2], key)
				if err != nil {
					return nil, err
				}
				var changed bool
				if c.New, changed = keyChange(was, is); !changed {
					continue
				}
			}
			if held = append(held, c); !keyed {
				break // the whole file waits: one line says it
			}
		}
		if whole := len(held) > 0 && held[len(held)-1].Path == f[2] && held[len(held)-1].Key == ""; whole {
			continue
		}
		if by := archives[disk(f[2])]; len(by) > 0 {
			held = append(held, Change{Path: f[2], Key: "opened as an archive", Added: f[0], Removed: f[1], New: by})
			continue
		}
		if to, err := links.toArchive(ctx, f[2]); err != nil {
			return nil, err
		} else if to {
			held = append(held, Change{Path: f[2], Key: "links to an archive", Added: f[0], Removed: f[1]})
			continue
		}
		loads, err := at.newLoads(ctx, m, f[2])
		if err != nil {
			return nil, err
		}
		if len(loads) > 0 {
			held = append(held, Change{Path: f[2], Key: "loads code", Added: f[0], Removed: f[1], New: loads})
		}
	}
	return held, nil
}

// Tailwind 4 runs the local program a style sheet names, in the build: no
// path says so. A sheet may import a file of any ending, so every one is read.
var (
	styleComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	styleLoad    = regexp.MustCompile(`(?i)@(?:plugin|config)[^;{}]*`)
)

// styleReadings are a sheet with its comments, for what looks like one may lie
// in a string, with a blank for each, and with nothing: a word may be joined.
var styleReadings = []func(string) string{
	func(s string) string { return s },
	func(s string) string { return styleComment.ReplaceAllString(s, " ") },
	func(s string) string { return styleComment.ReplaceAllString(s, "") },
}

func loadsOf(sheet string) (all []string) {
	for _, l := range styleLoad.FindAllString(sheet, -1) {
		all = append(all, strings.Join(strings.Fields(l), " "))
	}
	return all
}

// newLoads are the @plugin and @config words of p that main's has not, or not
// in the same reading.
func (at blobs) newLoads(ctx context.Context, m Merge, p string) (added []string, err error) {
	is, _, err := at(ctx, m.SHA, p)
	if err != nil || !slices.ContainsFunc(styleReadings, func(read func(string) string) bool { return styleLoad.MatchString(read(is)) }) {
		return nil, err
	}
	was, _, err := at(ctx, m.Tip, p)
	if err != nil {
		return nil, err
	}
	for _, read := range styleReadings {
		had := map[string]int{}
		for _, l := range loadsOf(read(was)) {
			had[l]++
		}
		for _, l := range loadsOf(read(is)) {
			if had[l]--; had[l] < 0 && !slices.Contains(added, l) {
				added = append(added, l)
			}
		}
	}
	return added, nil
}

// unread is a file that is not the JSON it should be: it equals nothing.
type unread struct{ at string }

// blobAt is the file p of rev. kind is what git has under that name, "" for
// nothing; only a blob has text.
func (r Repo) blobAt(ctx context.Context, rev, p string) (raw, kind string, err error) {
	there, err := run(ctx, r.Path, nil, "ls-tree", "--full-tree", rev, "--", p)
	if err != nil || there == "" {
		return "", "", err
	}
	if f := strings.Fields(there); len(f) < 3 || f[1] != "blob" {
		return "", "other", nil
	}
	raw, err = run(ctx, r.Path, nil, "cat-file", "blob", rev+":"+p)
	return raw, "blob", err
}

// blobs is blobAt, or what it said before.
type blobs func(ctx context.Context, rev, p string) (raw, kind string, err error)

// once reads each file of a commit one time: package.json is asked about once
// for each key that is held. A read that failed is tried again.
func (r Repo) once() blobs {
	type file struct{ raw, kind string }
	read := map[[2]string]file{}
	return func(ctx context.Context, rev, p string) (string, string, error) {
		f, ok := read[[2]string{rev, p}]
		if ok {
			return f.raw, f.kind, nil
		}
		raw, kind, err := r.blobAt(ctx, rev, p)
		if err == nil {
			read[[2]string{rev, p}] = file{raw, kind}
		}
		return raw, kind, err
	}
}

// jsonKey is one key of a file, nil when there is no such file or key. An
// error is a git that failed: it says nothing about the file.
func (at blobs) jsonKey(ctx context.Context, rev, p, key string) (any, error) {
	raw, kind, err := at(ctx, rev, p)
	if err != nil || kind == "" {
		return nil, err
	}
	if kind != "blob" { // a folder, a submodule
		return unread{rev}, nil
	}
	var top map[string]any
	if json.Unmarshal([]byte(raw), &top) != nil {
		return unread{rev}, nil
	}
	return top[key], nil
}

func (r Repo) jsonKey(ctx context.Context, rev, p, key string) (any, error) {
	return r.once().jsonKey(ctx, rev, p, key)
}

func keyChange(was, is any) (added []string, changed bool) {
	if reflect.DeepEqual(was, is) {
		return nil, false
	}
	old, _ := was.(map[string]any)
	now, _ := is.(map[string]any)
	for k := range now {
		if _, ok := old[k]; !ok {
			added = append(added, k)
		}
	}
	slices.Sort(added)
	return added, true
}

var plain = regexp.MustCompile(`^[A-Za-z0-9@._/-]{1,120}$`)

// name shows a worker's string as one word that cannot pass for our text.
func name(s string) string {
	if plain.MatchString(s) {
		return s
	}
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120])
	}
	return strconv.QuoteToASCII(s)
}

// Paths names each change in one line.
func Paths(held []Change) []string {
	var out []string
	for _, c := range held {
		s := name(c.Path)
		if c.Key != "" {
			s += " " + c.Key
		}
		s += fmt.Sprintf(" +%s/-%s", c.Added, c.Removed)
		for _, n := range c.New {
			s += " new " + name(n)
		}
		out = append(out, s)
	}
	return out
}

// Question is the one line the operator reads. It is a function of the head,
// so his answer counts for that head and no other.
func Question(head string, held []Change) string {
	return listed(380, fmt.Sprintf("hold @%s:", head), Paths(held), " Answer yes to land it, or say what to change.")
}

// heldUnnamed is Question when the brain refuses it: the diff shows the paths
// of this very commit, wherever the item's ref went since.
func heldUnnamed(head string, n int, main string) string {
	return fmt.Sprintf("hold @%s: held paths %d, not named here: the brain does not take an id or a key in one. "+
		"See git diff --stat %s...%s in the project's repository. Answer yes to land it, or say what to change.", head, n, main, head)
}

// listed is a question with as many of its parts as it has room for. One too
// long is passed over: a worker names them, and it would hide all that follow.
func listed(room int, q string, parts []string, end string) string {
	left := 0
	for _, s := range parts {
		if len(q)+len(s)+1 > room {
			left++
			continue
		}
		q += " " + s + ";"
	}
	if left > 0 {
		q += fmt.Sprintf(" and %d more, not listed.", left)
	}
	return q + end
}

// Answer finds the operator's last reply to exactly this question.
func Answer(evs []api.ItemEvent, question string) (answer string, ok bool) {
	return answerTo(evs, func(asked string) bool { return asked == question })
}

func answerTo(evs []api.ItemEvent, ours func(asked string) bool) (answer string, ok bool) {
	asked := false
	for _, ev := range evs {
		d, _ := ev.Data.(map[string]any)
		switch domain.ItemOp(ev.Op) {
		case domain.OpBlock:
			reason, _ := d["reason"].(string)
			asked = ours(reason)
		case domain.OpUnblock:
			if asked && ev.By == string(domain.PrincipalOperator) {
				answer, _ = d["answer"].(string)
				ok = true
			}
			asked = false
		}
	}
	return answer, ok
}

// textID names a question's text in the journal, which keeps the text itself
// only where the board may not have it.
func textID(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// question is one to the operator, and what he is asked instead when the brain
// refuses its text. Both name what they are about, so a yes to either binds.
// about, when set, is the start that names it: the rest may read otherwise the
// next time, and his answer still counts. Anybody can write that start and lie
// after it, so then only a text the lane's journal has is its question.
type question struct{ full, short, about string }

func (q question) file(ask func(string) error) (filed string, err error) {
	if err = ask(q.full); refusesText(err) {
		return q.short, ask(q.short)
	}
	return q.full, err
}

func (q question) answer(evs []api.ItemEvent, asked map[string]bool) (answer string, ok bool) {
	if q.about != "" {
		return answerTo(evs, func(text string) bool { return strings.HasPrefix(text, q.about) && asked[textID(text)] })
	}
	if answer, ok = Answer(evs, q.full); ok {
		return answer, ok
	}
	return Answer(evs, q.short)
}

// refusesText says whether the brain took a text for a secret.
func refusesText(err error) bool {
	no := (*brainclient.StatusError)(nil)
	return errors.As(err, &no) && no.Status == http.StatusUnprocessableEntity
}

// yes is a bare one: a condition after it is something to change.
var yes = regexp.MustCompile(`(?i)^\s*yes\s*[.!]?\s*$`)
