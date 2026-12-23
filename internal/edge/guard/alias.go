package guard

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The shell a call runs in knows the shortcuts of its owner: the tool loads
// them before the command. They are data of the rules (aliases), a name and
// the text the shell reads in its place: "-g NAME" stands at any word, "-s
// EXT" runs a file of that ending, any other name begins a command. A name
// the rules do not list may still be one of the git plugin of oh-my-zsh,
// which the general rules know. The typed words are asked, too: whether a
// shortcut stands there is the shell's to say, and one made by the command
// itself is known to it only when it reads on, at the next line or in an eval.

// hiddenAlias: the shell reads the text of a shortcut before it reads the
// command, so half a quote or an open block changes what stands behind it.
const hiddenAlias = "'{}' is a shortcut of the owner's shell whose text cannot be read on its own. Write out what it stands for."

// shellOptions are the short options of a shell: -ic, -l.
var shellOptions = regexp.MustCompile(`^-[A-Za-z]+$`)

// ownersShell are the long options that make a shell read the owner's files.
var ownersShell = set("--login", "--interactive")

var knownAliases = sync.OnceValue(func() map[string]string {
	if r, err := Parse(generalRules); err == nil && r.Aliases != nil {
		return *r.Aliases
	}
	return nil // Parse of the general rules is pinned by a test
})

// alias gives the texts a shortcut may have: each one the command itself gave
// it, and the owner's, which stands when the command never got to its own or
// made it in a shell that is gone. made: there is one of the command.
func (w *walker) alias(name string) (texts []string, made bool) {
	if w.expanding[name] { // a shortcut is not read again inside its own text
		return nil, false
	}
	texts = slices.Clone(w.aliases[name])
	made = len(texts) > 0
	if w.ownShell {
		return texts, made
	}
	text, ok := knownAliases()[name]
	if w.Aliases != nil {
		if own, has := (*w.Aliases)[name]; has {
			text, ok = own, true
		}
	}
	if ok {
		texts = union(texts, []string{text})
	}
	return texts, made
}

// readOn: the shell reads its next line, and knows the shortcuts made so far.
func (w *walker) readOn() {
	for name, texts := range w.fresh {
		if w.aliases == nil {
			w.aliases = map[string][]string{}
		}
		w.aliases[name] = union(w.aliases[name], texts)
	}
	w.fresh = nil
}

// shellText walks what a shell of its own reads (sh -c): it knows none of the
// owner's shortcuts, unless it is one the owner types into or its text reads
// them from a file. Such a text is asked again with them, from its start: a
// trap or a function before the file runs behind it.
func (w *walker) shellText(toks []string, text string, at *folders, depth int, fed bool) string {
	inner := *w
	inner.ownShell = !slices.ContainsFunc(toks[1:], func(t string) bool {
		return shellOptions.MatchString(t) && strings.ContainsAny(t, "il") || ownersShell[t]
	})
	if inner.ownShell {
		inner.aliases, inner.fresh, inner.expanding = nil, nil, nil
	}
	own := inner.ownShell
	r := inner.walk(text, at.child(), depth, false, fed)
	if own && !inner.ownShell && r == "" {
		r = inner.walk(text, at.child(), depth, false, fed)
	}
	w.docs, w.pushed, w.message, w.late = inner.docs, inner.pushed, inner.message, inner.late
	w.byBranch, w.moved = inner.byBranch, inner.moved
	return r
}

// commandWord is where a simple command has the word a shortcut can stand
// for, -1 for none. from is where the command begins behind its keywords.
func commandWord(seg []token) (from, at int) {
	begun, skip := false, 0
	for i, t := range seg {
		if t.op || i > 0 && seg[i-1].op {
			begun = true // a redirect: no keyword stands behind it
			continue
		}
		_, sets := assigned(t.text)
		switch {
		case skip > 0:
			skip--
		case !begun && !t.quoted && keywords[t.text]:
			from = i + 1
		case !t.quoted && (t.text == "repeat" || t.text == "function"):
			skip = 1
		case sets:
			begun = true
		case !t.quoted && (t.text == "time" || t.text == "nocorrect" || t.text == "-p"):
		default:
			return from, i
		}
	}
	return 0, -1
}

// maxReadings bounds the ways one command with shortcuts is read.
const maxReadings = 32

// readings are the ways to choose a text for each shortcut of a command, by
// the place of the text. The first word with a choice nobody made yet adds
// the others behind it.
type readings []map[string]int

func (r *readings) choose(n int, name string, texts []string) string {
	pick, chosen := (*r)[n][name]
	if !chosen {
		for i := 1; i < len(texts); i++ {
			other := maps.Clone((*r)[n])
			other[name] = i
			*r = append(*r, other)
		}
		(*r)[n][name] = 0
	}
	return texts[pick]
}

// aliased gives the text a command with a shortcut in it stands for in the
// reading n, and the shortcuts in it. sure: the owner's shell has one in the
// place of its first word. why refuses one that cannot be read.
func (w *walker) aliased(seg segment, r *readings, n int) (text string, names []string, sure bool, why string) {
	from, at := commandWord(seg.toks)
	parts := make([]string, 0, len(seg.toks))
	next := false // the shortcut before ends in a blank: the word behind it is one, too
	for i, t := range seg.toks {
		if i < from {
			continue
		}
		word := written(t)
		if !t.op {
			name, behind, made := "", "", false
			var texts []string
			if (i == at || next) && !t.quoted {
				name = t.text
				if texts, made = w.alias(name); len(texts) == 0 && path.Ext(name) != "" {
					name, behind = "-s "+path.Ext(name)[1:], " "+word
					texts, made = w.alias(name)
				}
			}
			next = false
			sure = sure || i == at && len(texts) > 0 && !made
			if len(texts) == 0 && !t.quoted {
				name, behind = "-g "+t.text, ""
				texts, _ = w.alias(name)
			}
			if len(texts) > 0 {
				body := r.choose(n, name, texts) + behind
				if !readsAlone(body) {
					return "", nil, false, strings.ReplaceAll(hiddenAlias, "{}", t.text)
				}
				word, names = body, append(names, name)
				next = strings.HasSuffix(body, " ") || strings.HasSuffix(body, "\t")
			} else {
				next = !t.quoted && t.text == "{" // zsh: if true { command }
			}
		}
		parts = append(parts, word)
	}
	return strings.Join(parts, " "), names, sure, ""
}

// readsAlone: the text neither leaves something open nor closes what stands
// before it. One that ends in && is read with what follows it; behind || or
// | what follows does not run as it is written.
func readsAlone(text string) bool {
	if text == unknownValue || strings.Contains(text, "<<") || strings.Contains(text, "#") {
		return false
	}
	toks, ok := tokenize(text)
	if !ok {
		return false
	}
	open := 0
	for i, t := range toks {
		switch {
		case t.op && t.text == "(" || keyword(t, opens):
			open++
		case t.op && t.text == ")" || keyword(t, closes):
			open--
		case t.op && i == len(toks)-1 && t.text != "&&" && t.text != ";":
			return false
		}
	}
	return open == 0
}

// written is a word of a command as a shell would read it again.
func written(t token) string {
	switch {
	case t.op || !t.quoted:
		return t.text
	case strings.Contains(t.text, "$"):
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`").Replace(t.text) + `"`
	}
	return "'" + strings.ReplaceAll(t.text, "'", `'\''`) + "'"
}

// expand walks what a command with shortcuts stands for, in its place: every
// way to read it, and the shell then holds what any of them left.
func (w *walker) expand(seg segment, at *folders, depth int, printing bool) (reason string, found, sure bool) {
	r := readings{{}}
	var before, after *folders
	for n := 0; n < len(r); n++ {
		text, names, known, why := w.aliased(seg, &r, n)
		if why != "" || len(names) == 0 {
			return why, why != "", false
		}
		if len(r) > maxReadings {
			return strings.ReplaceAll(hiddenAlias, "{}", names[0]), true, false
		}
		if n == 0 {
			before = at.clone()
		}
		here := before.clone()
		if reason = w.expandTo(text, names, seg, here, depth, printing); reason != "" {
			return reason, true, known
		}
		if sure = known; after == nil {
			after = here
		} else {
			after.merge(here)
		}
	}
	at.set(after)
	return "", true, sure
}

// expandTo walks one text of a command with shortcuts.
func (w *walker) expandTo(text string, names []string, seg segment, at *folders, depth int, printing bool) string {
	if r := w.refusedText(w.call, text); r != "" {
		return r
	}
	if w.expanding == nil {
		w.expanding = map[string]bool{}
	}
	for _, n := range names {
		w.expanding[n] = true
		defer delete(w.expanding, n)
	}
	return w.walk(text, at, depth, printing, seg.fed)
}

// noteAlias keeps the shortcuts the command itself makes.
func (w *walker) noteAlias(args []string) {
	if w.fresh == nil {
		w.fresh = map[string][]string{}
	}
	kind := ""
	for _, a := range args {
		switch name, text, ok := strings.Cut(a, "="); {
		case a == "-g" || a == "-s":
			kind = a + " "
		case ok && name != "" && unknown(text):
			w.fresh[kind+name] = union(w.fresh[kind+name], []string{unknownValue})
		case ok && name != "":
			w.fresh[kind+name] = union(w.fresh[kind+name], []string{text})
		}
	}
}

// nameOf is the name in a line of alias -L, and nothing of its text, which may
// hold a secret; "" for a line that makes no shortcut.
func nameOf(line string) string {
	name, _, ok := strings.Cut(strings.TrimPrefix(line, "alias "), "=")
	if !ok {
		return ""
	}
	return strings.ReplaceAll(strings.TrimPrefix(name, "-- "), "'", "")
}

// ParseAliases reads what `alias -L` of zsh prints, between whatever else
// the start of a shell says. unread are the names of the lines it cannot read.
func ParseAliases(printed string) (out map[string]string, unread []string) {
	out = map[string]string{}
	lines := strings.Split(printed, "\n")
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "alias ") {
			continue
		}
		first, text := lines[i], lines[i]
		toks, ok := tokenize(text)
		for n := i + 1; !ok && n < len(lines); n++ { // a text of more lines
			if text += "\n" + lines[n]; strings.HasPrefix(lines[n], "alias ") {
				break
			}
			if toks, ok = tokenize(text); ok {
				i = n
			}
		}
		if !ok || slices.ContainsFunc(toks, func(t token) bool { return t.op }) {
			if name := nameOf(first); name != "" {
				unread = append(unread, name)
			}
			continue
		}
		kind := ""
		for _, t := range toks[1:] {
			if t.text == "-g" || t.text == "-s" {
				kind = t.text + " "
			} else if name, body, ok := strings.Cut(t.text, "="); ok && name != "" {
				out[kind+name] = body
			}
		}
	}
	return out, unread
}
