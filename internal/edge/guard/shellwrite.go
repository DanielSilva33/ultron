package guard

import (
	"regexp"
	"strings"
)

var (
	inPlace     = regexp.MustCompile(`^(-[A-Za-z]*i|--in-place)`)
	sedScript   = regexp.MustCompile(`^--(expression|file)`)
	shortOption = regexp.MustCompile(`^-[A-Za-z]`)
	makesDirs   = regexp.MustCompile(`^-[A-Za-z]*d`)

	// writers are the programs whose words name what they write, with their
	// options that take a value.
	writers = map[string]string{"rm": "", "tee": "", "mv": "S", "cp": "S", "ln": "S", "install": "gmoBflS", "sed": "efl", "gsed": "efls"}
)

// shellWrites keeps an agent to the folders it may write: Write and Edit are
// checked file by file, and the shell must not be the way around them.
func (w *walker) shellWrites(name string, toks []string, redirects []redirect, at *folders) string {
	if w.general {
		return ""
	}
	for _, t := range writeTargets(name, toks, redirects) {
		if checkout, dir := w.stuckIn(at, t); checkout != "" {
			return maybeStuck(name+" "+t, checkout, dir)
		}
		file := at.resolve(t, at.cwd)
		if unknown(file) {
			continue
		}
		closed := (name == "rm" || name == "mv") && under(w.Root, file)
		if under(file, w.Root) {
			closed = true
			for _, f := range append([]string{*w.Worktrees}, w.Write.Agents...) {
				closed = closed && !inFolder(strings.ToLower(strings.TrimPrefix(file[len(w.Root):], "/")), strings.ToLower(f))
			}
		}
		for _, f := range w.Write.ShellClosed {
			f = w.resolve(f, w.Root)
			closed = closed || under(file, f) || (name == "rm" || name == "mv") && under(f, file)
		}
		if closed {
			return fill(w.Write.ShellReason, "{arg}", t)
		}
	}
	return ""
}

// writeTargets are the files a command writes or removes, as far as its
// words tell.
func writeTargets(name string, toks []string, redirects []redirect) (out []string) {
	for _, r := range redirects {
		if strings.Contains(r.op, ">") && r.target != "" && !(strings.HasPrefix(r.op, ">&") && stream.MatchString(r.target)) {
			out = append(out, r.target)
		}
	}
	values, ok := writers[name]
	if !ok {
		return out
	}
	sed := name == "sed" || name == "gsed"
	var pos []string
	into, script, edits, dirs := "", false, false, false
	for i := 1; i < len(toks); {
		t, after := toks[i], ""
		if i++; i < len(toks) {
			after = toks[i]
		}
		if t == "--" {
			pos = append(pos, toks[i:]...)
			break
		}
		dirs = dirs || makesDirs.MatchString(t)
		switch {
		case strings.HasPrefix(t, "--target-directory"):
			if _, into, ok = strings.Cut(t, "="); !ok {
				into = after
				i++
			}
		case sed && inPlace.MatchString(t):
			edits = true
			if t[len(t)-1] == 'i' && i < len(toks) && (after == "" || after[0] == '.' && !strings.Contains(after, "/")) {
				i++ // the suffix of BSD sed is a word of its own
			}
		case sed && sedScript.MatchString(t):
			script = true
			if !strings.Contains(t, "=") {
				i++
			}
		case shortOption.MatchString(t):
			switch last := t[len(t)-1:]; {
			case last == "t" && (name == "cp" || name == "mv" || name == "ln" || name == "install"):
				into = after
				i++
			case strings.Contains(values, last):
				script = script || last == "e" || last == "f"
				i++
			}
		case t == "-" || !strings.HasPrefix(t, "-"):
			pos = append(pos, t)
		}
	}
	switch {
	case sed && !edits:
		return out
	case sed && !script:
		return append(out, pos[min(1, len(pos)):]...)
	case sed || name == "rm" || name == "tee":
		return append(out, pos...)
	case name == "mv" && into != "":
		return append(append(out, pos...), into)
	case name == "mv" || into == "" && name == "install" && dirs:
		return append(out, pos...)
	case into != "":
		return append(out, into)
	case name == "ln" && len(pos) == 1:
		return append(out, ".")
	}
	return append(out, pos[max(0, len(pos)-1):]...)
}
