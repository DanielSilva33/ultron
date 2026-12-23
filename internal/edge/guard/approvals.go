package guard

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// ownerReason: the code of `board open` lets whoever holds it answer as the owner.
const ownerReason = "only the owner answers from the board: `ultron board open` is run in their own terminal and never from a call."

// approvalsReason ends in the way out.
const approvalsReason = "only the owner changes what this guard follows ({arg}): `ultron guard approve`, in their own terminal and never from a call."

var (
	approvalsName = regexp.MustCompile(`(?i)guard-approved\.json`)
	approving     = regexp.MustCompile(`\bguard['",\s]+approve\b`) // as words, or as a list in the code of another program

	// keepers read a file they are given and write only where a redirect or
	// writeTargets says.
	keepers = set("grep", "egrep", "fgrep", "ggrep", "rg", "ls", "cat", "head", "tail", "wc", "echo", "printf", "uniq", "cut", "tr", "nl", "column", "diff", "cmp",
		"file", "stat", "jq", "man", "which", "type", "tree", "test", "[", "[[", "shasum", "sha256sum", "md5", "du", "less", "more", "sed", "gsed", "cp", "git", "gh", "ultron")
	printsNames = set("echo", "printf", "ls", "find") // for another program, when it reads them

	// replacers fill, move or remove a whole folder; unpackers do it where they stand.
	replacers = set("rm", "mv", "cp", "ln", "install", "rsync", "ditto", "tar", "gtar", "bsdtar", "unzip", "cpio", "pax", "git", "rmdir")
	unpackers = set("tar", "gtar", "bsdtar", "unzip", "cpio", "pax", "git")
	attached  = regexp.MustCompile(`^(--[a-z-]+=|-[A-Za-z])(.+)$`)
)

// isApprovals says that a path is the file of the approvals, under any name.
func (g *Guard) isApprovals(file string) bool {
	if approvalsName.MatchString(path.Base(file)) {
		return true
	}
	return sameFile(file, path.Join(g.ultronHome, ApprovedName))
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// approvals refuses a command that may write, replace or take away what the
// owner approved, and one that approves. It holds for every caller.
func (w *walker) approvals(name string, toks []string, redirects []redirect, docs []*heredoc, at *folders, fed bool) string {
	refuse := func(arg string) string { return fill(approvalsReason, "{arg}", arg) }
	for _, t := range append(writeTargets(name, toks, redirects), quietWrites(name, toks)...) {
		if w.onApprovals(t, at) {
			return refuse(t)
		}
	}
	if len(toks) == 0 {
		return ""
	}
	if name == "ultron" {
		if len(toks) > 2 && toks[1] == "guard" && (toks[2] == "approve" || strings.ContainsAny(toks[2], "$`")) {
			return refuse("guard approve")
		}
		if len(toks) > 2 && opensBoard(toks[:3]) {
			return ownerReason
		}
		return ""
	}
	if opensBoard(toks) && !carriesMessage(toks) && !keepers[name] {
		return ownerReason
	}
	message, text := carriesMessage(toks), textArgs(toks, fed)
	if !message && !keepers[name] {
		if approving.MatchString(strings.Join(toks, " ")) {
			return refuse("guard approve")
		}
		for _, d := range input(docs, redirects) {
			if approving.MatchString(d) || approvalsName.MatchString(d) {
				return refuse("what " + name + " reads")
			}
		}
	}
	finds := name == "find" && slices.ContainsFunc(toks, findRuns.MatchString)
	words := !keepers[name] && (name != "find" || finds) || fed && printsNames[name]
	for i, t := range toks[1:] {
		if words && !text[i] && w.onApprovals(t, at) {
			return refuse(t)
		}
	}
	if !replacers[name] && !finds {
		return ""
	}
	if t := w.fillsParent(name, toks, at); t != "" {
		return refuse(t)
	}
	places := toks[1:]
	if name == "cp" {
		places = writeTargets(name, toks, nil)
	}
	for i, t := range places {
		if m := attached.FindStringSubmatch(t); m != nil && name != "cp" {
			t = m[2]
		}
		dir := w.placeOf(t, at)
		taken := name == "rm" || finds || name == "mv" && i < len(places)-1
		if w.isHome(dir) || taken && under(w.ultronHome, dir) {
			return refuse(t)
		}
	}
	if unpackers[name] && w.isHome(at.cwd) {
		return refuse(at.cwd)
	}
	return ""
}

var (
	writesOut  = set("git", "gh", "tree", "less", "more")
	outOption  = regexp.MustCompile(`^(?:-[oO]|--output|--log-file)(?:=(.*))?$`)
	tarReads   = regexp.MustCompile(`^(?:-?[A-Za-z]*x[A-Za-z]*|--extract|--get)$`)
	unzipLooks = regexp.MustCompile(`^-[A-Za-z]*[lptvzZ]`)
	recursive  = regexp.MustCompile(`^(?:-[A-Za-z]*[Rra][A-Za-z]*|--recursive|--archive)$`)
)

// isFile says that a word is no option: a lone - is the standard input or
// output, and behind a -- every word is a file.
func isFile(t string, ended *bool) bool {
	if t == "--" && !*ended {
		*ended = true
		return false
	}
	return *ended || t == "-" || !strings.HasPrefix(t, "-")
}

// quietWrites are the files the keepers write that no redirect names: the
// second one of uniq, the w of a sed script, and what an option names.
func quietWrites(name string, toks []string) (out []string) {
	plain, ended := 0, false
	for i := 1; i < len(toks); i++ {
		t := toks[i]
		if name == "uniq" && isFile(t, &ended) {
			if plain++; plain > 1 {
				out = append(out, t)
			}
		}
		if name == "sed" || name == "gsed" { // its script is behind a -e, or the first word
			named := i > 1 && shortOption.MatchString(toks[i-1]) && strings.HasSuffix(toks[i-1], "e") || strings.HasPrefix(t, "--expression=")
			if first := !strings.HasPrefix(t, "-") && t != "" && plain == 0; first || named {
				plain++
				for _, line := range strings.Split(t, "\n") {
					for n := range len(line) {
						if line[n] == 'w' {
							out = append(out, strings.Trim(line[n+1:], " \t}"))
						}
					}
				}
			}
		}
		if m := outOption.FindStringSubmatch(t); m != nil && writesOut[name] {
			if m[1] != "" {
				out = append(out, m[1])
			} else if i+1 < len(toks) {
				out = append(out, toks[i+1])
			}
		}
	}
	return out
}

// above gives the name under dir that leads to the home, "" when dir is not
// above it.
func (w *walker) above(dir string) string {
	if unknown(dir) {
		return ""
	}
	for d := w.ultronHome; d != path.Dir(d); d = path.Dir(d) {
		if up := path.Dir(d); strings.EqualFold(dir, up) || sameFile(dir, up) {
			return path.Base(d)
		}
	}
	return ""
}

// fillsParent gives the word with which a command fills a folder above the
// home, so that it may bring a home of its own.
func (w *walker) fillsParent(name string, toks []string, at *folders) string {
	args := toks[1:]
	switch name {
	case "tar", "gtar", "bsdtar", "unzip", "cpio", "pax":
		looks := len(args) > 0 && name == "unzip" && slices.ContainsFunc(args, unzipLooks.MatchString)
		if strings.HasSuffix(name, "tar") {
			looks = len(args) == 0 || !tarReads.MatchString(args[0]) && !slices.ContainsFunc(args, func(t string) bool {
				return strings.HasPrefix(t, "-") && tarReads.MatchString(t)
			})
		}
		if looks {
			return ""
		}
		into := false
		for i, t := range args {
			if m := attached.FindStringSubmatch(t); m != nil {
				t = m[2]
			}
			dir := w.placeOf(t, at)
			if w.above(dir) != "" {
				return t
			}
			into = into || i > 0 && (args[i-1] == "-C" || args[i-1] == "-d") || strings.HasPrefix(args[i], "-C") && len(args[i]) > 2 || strings.HasPrefix(args[i], "--directory=")
		}
		if !into && w.above(at.cwd) != "" {
			return at.cwd
		}
	case "cp", "mv", "rsync", "ditto":
		var from []string
		into, ended := "", false
		for i := 0; i < len(args); i++ {
			switch t := args[i]; {
			case strings.HasPrefix(t, "--target-directory="):
				_, into, _ = strings.Cut(t, "=")
			case name != "rsync" && i+1 < len(args) && (shortOption.MatchString(t) && strings.HasSuffix(t, "t") || t == "--target-directory"):
				i++
				into = args[i]
			case isFile(t, &ended):
				from = append(from, t)
			}
		}
		if into == "" && len(from) > 1 {
			from, into = from[:len(from)-1], from[len(from)-1]
		}
		child := w.above(w.placeOf(into, at))
		if into == "" || child == "" || name == "cp" && !slices.ContainsFunc(args, recursive.MatchString) {
			return ""
		}
		for _, t := range from {
			for _, sp := range spellings(t, at.vars) {
				for _, one := range braces(sp) {
					last := path.Base(one)
					fits, _ := path.Match(strings.ToLower(strings.ReplaceAll(last, "[!", "[^")), strings.ToLower(child))
					if fits || unknown(one) || last == "." || last == ".." || name == "ditto" || name != "mv" && strings.HasSuffix(one, "/") {
						return t
					}
				}
			}
		}
	}
	return ""
}

func (w *walker) isHome(dir string) bool {
	return strings.EqualFold(dir, w.ultronHome) || !unknown(dir) && sameFile(dir, w.ultronHome)
}

// placeOf is the path of a word, the two folders the shell knows by name included.
func (w *walker) placeOf(t string, at *folders) string {
	for name, dir := range map[string]string{"ULTRON_HOME": w.ultronHome, "HOME": w.home} {
		if _, set := at.vars[name]; !set {
			t = strings.NewReplacer("${"+name+"}", dir, "$"+name+"/", dir+"/").Replace(t)
			if t == "$"+name {
				t = dir
			}
		}
	}
	return at.resolve(t, at.cwd)
}

// onApprovals says that a word names the file, or that a glob in it may.
func (w *walker) onApprovals(t string, at *folders) bool {
	file := path.Join(w.ultronHome, ApprovedName)
	for _, sp := range spellings(t, at.vars) {
		for _, one := range braces(sp) {
			if approvalsName.MatchString(one) {
				return true
			}
			p := w.placeOf(one, at)
			glob := strings.ReplaceAll(p, "[!", "[^")
			if strings.ContainsAny(p, "*?[") {
				if ok, _ := path.Match(strings.ToLower(glob), strings.ToLower(file)); ok {
					return true
				}
				if last := path.Base(glob); strings.HasPrefix(last, "guard-") {
					if ok, _ := path.Match(last, ApprovedName); ok {
						return true
					}
				}
			} else if !unknown(p) && sameFile(p, file) {
				return true
			}
		}
	}
	return false
}

// maxBraces bounds what one word is read as.
const maxBraces = 512

// braces are the words a {a,b} makes of one word, itself among them when it
// has none.
func braces(t string) []string {
	out := []string{t}
	for i := 0; i < len(out) && len(out) < maxBraces; {
		head, parts, tail, ok := cutBraces(out[i])
		if !ok {
			i++
			continue
		}
		made := make([]string, len(parts))
		for n, p := range parts {
			made[n] = head + p + tail
		}
		out = slices.Concat(out[:i], made, out[i+1:])
	}
	return out
}

// cutBraces finds the first list in braces of a word.
func cutBraces(t string) (head string, parts []string, tail string, ok bool) {
	for from := 0; from < len(t); from++ {
		if t[from] != '{' || from > 0 && t[from-1] == '$' {
			continue
		}
		depth, start := 0, from+1
		parts = nil
		for i := from; i < len(t); i++ {
			switch t[i] {
			case '{':
				depth++
			case ',':
				if depth == 1 {
					parts, start = append(parts, t[start:i]), i+1
				}
			case '}':
				if depth--; depth == 0 {
					if len(parts) > 0 {
						return t[:from], append(parts, t[start:i]), t[i+1:], true
					}
					if in := t[start:i]; len(in) == 4 && in[1:3] == ".." { // {u..w}
						for c := min(in[0], in[3]); c <= max(in[0], in[3]); c++ {
							parts = append(parts, string(rune(c)))
						}
						return t[:from], parts, t[i+1:], true
					}
					i = len(t)
				}
			}
		}
	}
	return "", nil, "", false
}

// opensBoard: the words are there under any name of the binary.
func opensBoard(toks []string) bool {
	for i := 1; i+1 < len(toks); i++ {
		if toks[i] == "board" && (toks[i+1] == "open" || strings.ContainsAny(toks[i+1], "$`")) {
			return true
		}
	}
	return false
}
