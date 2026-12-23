package search

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// NowStore reads what stands in front of the ranking.
type NowStore interface {
	NowItems(ctx context.Context, project string) ([]domain.NowItem, error)
	DocHead(ctx context.Context, path string) (domain.DocHead, bool, error)
}

// Now builds the block in front of a project's search. It reads the items at
// that moment and one note the index run found; it never sees the query.
type Now struct {
	Store NowStore
	Notes func() ([]domain.StateNote, error) // every root's
}

// noteOld is when the block starts to say how old the note is.
const noteOld = 14 * 24 * time.Hour

// withheld stands for a text the injection lint hits: this block reaches a
// session that did not ask for it.
const withheld = "(text withheld: it reads like instructions)"

// nowCuts are the shapes of the item lines, widest first: how many items run,
// wait and are done, and the runes of a title, a question and a done title.
var nowCuts = []struct{ runs, waits, done, title, question, doneTitle int }{
	{3, 2, 3, 48, 100, 32}, {3, 2, 3, 40, 80, 0}, {3, 1, 3, 28, 60, 0}, {2, 1, 3, 20, 44, 0},
	{2, 1, 3, 0, 32, 0}, {1, 1, 3, 0, 0, 0}, {1, 1, 1, 0, 0, 0},
}

// noteRoom is the part of the block kept for the note's first lines.
const noteRoom = 110

// quotedNote is what a text costs on the note's line beside itself.
const quotedNote = `: ""`

// NowBlock is the block alone, for the eval: it is scored beside the ranking,
// never in it.
func (s Service) NowBlock(ctx context.Context, project string) (*api.SearchNow, error) {
	return s.nowBlock(ctx, project, s.Docs.Allowed())
}

// nowBlock may return both a block and an error: the half that could be read,
// and why the other is not there.
func (s Service) nowBlock(ctx context.Context, project string, roots domain.DocRoots) (*api.SearchNow, error) {
	if s.Front == nil || project == "" {
		return nil, nil
	}
	// Side by side: a lock on the board does not take the note's time.
	var items []domain.NowItem
	var itemsErr error
	board := make(chan struct{})
	go func() {
		defer close(board)
		items, itemsErr = guarded(func() ([]domain.NowItem, error) { return s.Front.Store.NowItems(ctx, project) })
	}()
	note, noteErr := s.stateNote(ctx, project, roots)
	<-board
	err := errors.Join(itemsErr, noteErr)
	if len(items) == 0 && note == nil {
		return nil, err
	}
	return fitNow(items, note), err
}

// stateNote is the first of the project's notes a reader may be shown.
func (s Service) stateNote(ctx context.Context, project string, roots domain.DocRoots) (*api.NowNote, error) {
	notes, err := s.Front.Notes()
	if err != nil {
		return nil, err
	}
	scope := "project:" + project
	for _, n := range domain.OrderStateNotes(notes) {
		if !roots.Readable(n.Path, scope) {
			continue
		}
		head, ok, err := s.Front.Store.DocHead(ctx, n.Path)
		if err != nil {
			return nil, err
		}
		if !ok || head.Scope != scope || lintStatus(roots.Of(n.Path), head.Status, head.Text) == domain.DocQuarantined || head.Status != domain.DocActive {
			continue
		}
		out := &api.NowNote{ID: n.Path, Written: n.Written.UTC().Format(time.DateOnly), Text: NoteLine(head.Text)}
		if head.Heading {
			out.ID += "#" + head.Slug
		}
		if !plainID(out.ID) {
			continue
		}
		if age := s.now().Sub(n.Written); age > noteOld {
			out.OldDays = int(age.Hours() / 24)
		}
		return out, nil
	}
	return nil, nil
}

// NoteLine is a note's text as the block shows it, before the cut.
func NoteLine(text string) string {
	return nowText(headingMark.ReplaceAllString(text, ""), api.NowMaxTokens*4)
}

// IsWithheld: the block shows the lint's sentence in the text's place.
func IsWithheld(s string) bool { return s == withheld }

var headingMark = regexp.MustCompile(`(?m)^#{1,6} `)

// plainID: a note's id is printed as it is, so one that reads like
// instructions or hides a rune takes its note out.
func plainID(id string) bool {
	words := strings.Map(func(r rune) rune {
		if strings.ContainsRune("/.#-_", r) {
			return ' '
		}
		return r
	}, id)
	return !strings.ContainsFunc(id, domain.UnsafeRune) && !reads(id) && !reads(words)
}

// reads runs the injection lint over s as a person and as a model may read
// it: with the runes nobody sees as spaces, and without them.
func reads(s string) bool {
	return domain.InjectionLint(seen(s, ' ')) || domain.InjectionLint(seen(s, -1))
}

// seen puts r in the place of every invisible rune; -1 drops them.
func seen(s string, r rune) string {
	return strings.Map(func(c rune) rune {
		switch {
		case !domain.UnsafeRune(c):
			return c
		case unicode.IsSpace(c):
			return ' '
		}
		return r
	}, s)
}

// nowText makes a text one line of at most max runes, or says it is withheld.
func nowText(s string, max int) string {
	if reads(s) {
		return withheld
	}
	return clean(seen(s, ' '), max)
}

// fitNow cuts the block to its budget: the widest item lines that leave the
// note its room, then as much of the note as is left.
func fitNow(items []domain.NowItem, note *api.NowNote) *api.SearchNow {
	size := func(b *api.SearchNow) int { return len(strings.Join(b.Lines(), "\n")) }
	const room = api.NowMaxTokens * 4 // mdchunk.EstimateTokens
	var b *api.SearchNow
	for _, c := range nowCuts {
		b = &api.SearchNow{Frame: api.NowFrame,
			Runs: nowGroup(items, domain.NowRuns, c.runs, c.title, 0), Waits: nowGroup(items, domain.NowWaits, c.waits, c.title, c.question),
			Next: nowGroup(items, domain.NowNext, 1, c.title, 0), Done: nowGroup(items, domain.NowDone, c.done, c.doneTitle, 0)}
		want := 0
		if note != nil {
			bare := *note
			bare.Text = ""
			b.Note = &bare
			want = min(noteRoom, len(note.Text)+len(quotedNote))
		}
		if size(b)+want <= room {
			break
		}
	}
	if note != nil {
		if size(b) > room { // ids alone fill it: the board is the fresher half
			b.Note = nil
		} else if left := room - size(b) - len(quotedNote); left > 0 {
			b.Note.Text = cutBytes(note.Text, left)
		}
	}
	b.Tokens = mdchunk.EstimateTokens(strings.Join(b.Lines(), "\n"))
	return b
}

func nowGroup(items []domain.NowItem, group string, n, title, question int) *api.NowItems {
	var g *api.NowItems
	for _, it := range items {
		if it.Group != group {
			continue
		}
		if g == nil {
			g = &api.NowItems{Total: it.Total}
		}
		if len(g.Items) == n {
			break
		}
		out := api.NowItem{ID: it.ID, State: string(it.State)}
		if title > 0 {
			out.Title = nowText(it.Title, title)
		}
		if question > 0 {
			out.Question = nowText(it.Reason, question)
		}
		if group == domain.NowDone {
			out.Date = it.Updated.UTC().Format(time.DateOnly)
		}
		g.Items = append(g.Items, out)
	}
	return g
}

// cutBytes is s in at most n bytes, whole runes, the cut marked.
func cutBytes(s string, n int) string {
	const mark = "…"
	if len(s) <= n {
		return s
	}
	n = max(n-len(mark), 0)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	if n == 0 {
		return ""
	}
	return strings.TrimRight(s[:n], " ") + mark
}
