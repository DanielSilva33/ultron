package guard

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A function the command defines may run the words it is called with. Its body
// says which: "$@" where a command begins hands on all of them, a shift before
// it all but the first, and python3 x.py "$@" none.

// handsOn: of the words behind the name of a function, the command begins at
// one from lo to hi. whole: at lo, and everything behind it belongs to it.
// text: a shell may read one of them as a text. The zero value runs none.
type handsOn struct {
	lo, hi      int
	whole, text bool
}

const lastWord = 1 << 20

var (
	everyWord   = regexp.MustCompile(`^\$(?:[@*]|\{[@*]\}|\{[@*]:([1-9][0-9]*)[:}].*)$`) // "$@", "${@:2}"
	oneWord     = regexp.MustCompile(`^\$(?:([1-9])|\{([1-9][0-9]*)(?:[:}-].*)?)$`)      // "$1", "${1:-x}"
	readsWords  = regexp.MustCompile(`\$(?:[=^~]*[@*1-9]|\{[^}]*[@*1-9])`)               // any of them, somewhere in a text
	loopWords   = set("for", "foreach", "select", "while", "until", "repeat")
	definesFunc = regexp.MustCompile(`\bfunction\b|\(\s*\)`)
)

// noteFuncs reads the functions a text defines, before any of it is asked: one
// may call another that stands behind it.
func (w *walker) noteFuncs(segs []segment) {
	type def struct {
		names []string
		body  []segment
	}
	var defs []def
	for i := range segs {
		if names, body := defined(segs, i); len(names) > 0 {
			defs = append(defs, def{names, body})
		}
	}
	for again, n := true, 0; again && n <= len(defs); n++ {
		again = false
		for _, d := range defs {
			b := bodyWalk{w: w, holds: map[string]span{}}
			if shiftsInLoop(d.body) { // it stands behind what the next round runs
				b.high = lastWord
			}
			b.read(d.body)
			for _, name := range d.names {
				if w.funcs == nil {
					w.funcs = map[string]handsOn{}
				}
				had, known := w.funcs[name]
				if now := had.or(b.found); !known || now != had {
					w.funcs[name], again = now, true
				}
			}
		}
	}
}

// or is what holds when either may.
func (a handsOn) or(b handsOn) handsOn {
	switch {
	case a.hi == 0:
		return b
	case b.hi == 0:
		return a
	case a.lo == b.lo && a.hi == b.hi:
		return handsOn{a.lo, a.hi, a.whole || b.whole, a.text || b.text}
	}
	return handsOn{min(a.lo, b.lo), max(a.hi, b.hi), false, a.text || b.text}
}

// span are words of the call, from the first to the last.
type span struct{ lo, hi int }

// defined gives the names and the body of a function whose head is the command
// at i: name ( ), or function name.
func defined(segs []segment, i int) (names []string, body []segment) {
	toks := segs[i].toks
	from, first := i+1, []token(nil)
	if at := slices.IndexFunc(toks, func(t token) bool { return keyword(t, set("function")) }); at >= 0 {
		names = words(toks[at+1:])
		if open := slices.IndexFunc(toks, func(t token) bool { return keyword(t, set("{")) }); open > at {
			names, first = words(toks[at+1:open]), toks[open:]
		}
	} else if segs[i].head {
		names = words(behindKeywords(toks))
	}
	if len(names) == 0 {
		return nil, nil
	}
	body = slices.Clone(segs[from:])
	if first != nil {
		here := segs[i]
		here.toks = first
		body = slices.Insert(body, 0, here)
	}
	if len(body) == 0 {
		return nil, nil
	}
	switch head := body[0]; {
	case keyword(head.toks[0], set("{")):
		open := 0
		for n, s := range body {
			for _, t := range s.toks {
				if keyword(t, set("{")) {
					open++
				} else if keyword(t, set("}")) {
					open--
				}
			}
			if open <= 0 {
				return names, body[:n+1]
			}
		}
	case head.depth > segs[i].depth:
		if n := slices.IndexFunc(body, func(s segment) bool { return s.depth <= segs[i].depth }); n > 0 {
			return names, body[:n]
		}
	case !keyword(head.toks[0], opens): // zsh: a body of one command
		return names, body[:1]
	}
	return names, body // where it ends is not read: all that follows is asked
}

// bodyWalk reads the body of a function.
type bodyWalk struct {
	w           *walker
	low, high   int             // how many words were shifted away, at least and at most
	block, loop int             // the blocks and the loops open
	holds       map[string]span // the names that hold words of the call, and which
	found       handsOn
	nested      int
}

// shifted are the words lo to hi of now, counted from the call.
func (b *bodyWalk) shifted(lo, hi int) span {
	return span{min(lo+b.low, lastWord), min(hi+b.high, lastWord)}
}

func (b *bodyWalk) add(s span, whole, text bool) {
	b.found = b.found.or(handsOn{s.lo, s.hi, whole && s.lo == s.hi, text})
}

// hold: the name may hold what a text gives it.
func (b *bodyWalk) hold(name, text string) {
	s, ok := b.wordsIn(text)
	if had, held := b.holds[name]; held && ok {
		s = span{min(s.lo, had.lo), max(s.hi, had.hi)}
	}
	if ok {
		b.holds[name] = s
	}
}

// wordsIn are the words of the call a text may hold.
func (b *bodyWalk) wordsIn(text string) (s span, ok bool) {
	if m := oneWord.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1] + m[2])
		return b.shifted(n, n), true
	}
	if m := used.FindStringSubmatch(text); m != nil && plainRead(text, m[1]) {
		s, ok = b.holds[m[1]]
		return s, ok
	}
	return span{1, lastWord}, b.given(text)
}

// plainRead: the text is the value of that name and no more.
func plainRead(text, name string) bool { return text == "$"+name || text == "${"+name+"}" }

// text reads a text the body gives to a shell of any kind.
func (b *bodyWalk) text(code string) {
	if b.nested > maxNesting || !strings.Contains(code, "$") {
		return
	}
	segs, ok := segments(code)
	if !ok {
		return // the walk refuses it
	}
	inner := *b
	inner.nested, inner.block, inner.holds = b.nested+1, 1, maps.Clone(b.holds)
	inner.read(segs)
	b.found = inner.found
}

func (b *bodyWalk) read(body []segment) {
	for i, s := range body {
		for _, t := range s.toks {
			switch {
			case keyword(t, loopWords):
				b.loop++
				b.block++
			case keyword(t, set("if", "case", "{")):
				b.block++
			case keyword(t, set("done", "end")):
				b.loop, b.block = max(0, b.loop-1), b.block-1
			case keyword(t, set("fi", "esac", "}")):
				b.block--
			}
			for _, sub := range t.subs {
				b.text(sub)
			}
			if a, ok := assigned(t.text); ok {
				b.hold(a.name, a.value)
			}
		}
		if s.array { // a=( "$@" )
			if last := body[max(0, i-1)].toks; slices.ContainsFunc(s.toks, func(t token) bool { return b.given(t.text) }) {
				b.holds[strings.TrimRight(last[len(last)-1].text, "+=")] = span{1, lastWord}
			}
			continue
		}
		toks, _ := takeRedirects(s.toks)
		u, _ := b.w.projectWrappers(unwrap(toks), false)
		if len(u.toks) > 0 {
			b.command(u.toks, i > 0 && (s.before == "&&" || s.before == "||" || pipes(s.before)) || s.depth > body[0].depth)
		}
	}
}

func shiftsInLoop(body []segment) bool {
	open := 0
	for _, s := range body {
		for i, t := range s.toks {
			switch {
			case keyword(t, loopWords):
				open++
			case keyword(t, set("done", "end")):
				open--
			case open > 0 && t.text == "shift" && len(behindKeywords(s.toks[:i])) == 0:
				return true
			}
		}
	}
	return false
}

// given: the text holds a word of the call.
func (b *bodyWalk) given(text string) bool {
	return readsWords.MatchString(text) || slices.ContainsFunc(used.FindAllStringSubmatch(text, -1), func(m []string) bool { return b.holds[m[1]].hi > 0 })
}

// command reads one command of the body. maybe: it may not run, or in a shell
// that is gone behind it.
func (b *bodyWalk) command(toks []string, maybe bool) {
	name := path.Base(toks[0])
	switch {
	case name == "shift" || name == "set" && slices.ContainsFunc(toks[1:], b.given):
		n, err := 1, error(nil)
		if len(toks) > 1 {
			n, err = strconv.Atoi(toks[1])
		}
		switch {
		case err != nil || b.loop > 0 || name == "set":
			b.high = lastWord
		case maybe || b.block > 1:
			b.high += n
		default:
			b.low, b.high = b.low+n, b.high+n
		}
		return
	case loopWords[name]: // for name in "$@", for name ("$@"), for name
		if in := slices.Index(toks, "in"); len(toks) > 1 && (in < 0 || slices.ContainsFunc(toks[in:], b.given)) {
			b.holds[toks[1]] = span{1, lastWord}
		}
		return
	case name == "eval" || name == "trap":
		b.text(strings.Join(toks[1:], " "))
		return
	}
	if command, inline := shellCall(toks); shells[name] && inline {
		b.text(command)
		return
	}
	b.begins(toks, 0, 0, true)
	for _, call := range startedIn(name, toks) {
		b.begins(call, 0, 0, true)
	}
	if h, ok := b.w.funcs[toks[0]]; ok { // what its body says, and no more
		if h.hi > 0 {
			b.begins(toks, h.lo, h.hi, h.text)
		}
		return
	}
	for _, at := range b.w.asked(toks) {
		if b.begins(toks, at, at, runText[name]); runText[name] && strings.ContainsAny(toks[at], " \t\n") {
			b.text(toks[at])
		}
	}
}

// begins: a command begins at one of the words from lo to hi. Which word of
// the call is that?
func (b *bodyWalk) begins(toks []string, lo, hi int, text bool) {
	for i := 0; i < len(toks) && i <= hi; i++ {
		t := toks[i]
		if m := everyWord.FindStringSubmatch(t); m != nil { // it may stand for many words, or for none
			from := 1
			if m[1] != "" {
				from, _ = strconv.Atoi(m[1])
			}
			b.add(b.shifted(from+max(lo-i, 0), from+hi-i), i == 0 && hi == 0, text)
		} else if s, ok := b.wordsIn(t); ok && i >= lo && strings.HasPrefix(t, "$") {
			b.add(s, false, text)
		}
	}
}

// handed asks a call of a function that runs its words.
func (w *walker) handed(h handsOn, toks []string, assigns []assign, at *folders, fed bool, depth int) string {
	if !h.whole || h.lo >= len(toks) {
		return ""
	}
	seg := segment{fed: fed}
	for _, a := range assigns {
		seg.toks = append(seg.toks, token{text: a.name + "=" + a.value})
	}
	for _, t := range toks[h.lo:] {
		seg.toks = append(seg.toks, token{text: t, quoted: true})
	}
	stayed := at.clone()
	_, r := w.stepIn(seg, nil, at, depth, false)
	at.merge(stayed) // the function may not come to it
	return r
}
