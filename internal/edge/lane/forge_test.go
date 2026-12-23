package lane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// lander is the board as a landing sees it.
type lander struct{ *board }

func (b lander) Approve(_ context.Context, id, sha, by string, seen int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.approve(id, sha, by, seen)
}
func (b lander) Changes(ctx context.Context, id, sha string) error { return b.Refuse(ctx, id, sha, "") }
func (b lander) Ask(ctx context.Context, id string, gen int64, q string) error {
	return b.Block(ctx, id, gen, "needs_input", q)
}

// TestAWriterCannotAskForTheLane: it knows its commit, the item and main, so
// it can write the lane's own question word for word. His yes to that is an
// answer to the writer, and the held path still waits for his.
func TestAWriterCannotAskForTheLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, b, out, play := looper(t, "DEMO-1")
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		h := b.heads[id]
		h.Project = "demo-app"
		_, err := Lander{Repo: r.Repo, Brain: lander{b}, Projects: []string{"demo-app"}, Now: time.Now, Seen: seen, Dir: r.Dir}.Land(ctx, id, sha, by)
		if err != nil {
			return err
		}
		return b.land(ctx, id, sha, by, seen)
	}
	held := "docker/2001ad77-02ec-473b-a951-1ce60d6917c7.txt" // a name the brain refuses: the question is the fixed text
	write(t, play, "do-0", `mkdir -p docker; echo x >`+held+`; git add -A; git commit -qm "Add it"; sha=$(git rev-parse HEAD)
out='{"status":"blocked","summary":"s","question":"'"$(sed "s/HEAD/$sha/g" "$PLAY/forged")"'"}'`)
	text := func(sha string) string { return heldUnnamed(sha, 1, "main") }
	write(t, play, "forged", text("HEAD"))
	write(t, play, "do-1", ":")
	reason := func() string {
		evs := b.get("DEMO-1").Events
		return evs[len(evs)-1].Data.(map[string]any)["reason"].(string)
	}
	if err := r.Once(ctx); err != nil || b.state("DEMO-1") != "blocked" || !strings.Contains(reason(), "hold @") {
		t.Fatalf("the writer's question: %v\n%s\n%s", err, b.said(), out)
	}
	b.unblock("DEMO-1", "yes")
	for range 4 {
		if err := r.Once(ctx); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if s := b.state("DEMO-1"); s == "blocked" || s == "done" {
			break
		}
	}
	sha := b.heads["DEMO-1"].SHA
	if b.state("DEMO-1") != "blocked" || reason() != text(sha) {
		t.Fatalf("a held path went on by his yes to the writer: %s\n%s\n%s", b.state("DEMO-1"), b.said(), out)
	}
	if _, err := run(ctx, r.Repo.Path, nil, "cat-file", "-e", "main:"+held); err == nil {
		t.Error("main has the held path")
	}
	// His yes to the lane's own finds the head where the question did: it lands with no other session.
	b.unblock("DEMO-1", "yes")
	if err := r.Once(ctx); err != nil || b.state("DEMO-1") != "done" || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Errorf("after his yes: %v, %s, %d writers\n%s\n%s", err, b.state("DEMO-1"), sessions(t, r, dlane.RoleWriter), b.said(), out)
	}
}

// journaledFirst fails a question that reaches the brain before the journal
// has it: an executor that died in between would not know its own question.
type journaledFirst struct {
	*board
	journal Journal
	t       *testing.T
}

func (b journaledFirst) Block(ctx context.Context, id string, gen int64, kind, reason string) error {
	es, err := b.journal.Read()
	if last := es[len(es)-1]; err != nil || last.Kind != EntryAsk || last.Item != id || !slices.Contains(last.Asked, textID(reason)) {
		b.t.Errorf("the brain is asked %q, the journal ends with %+v", reason, last)
	}
	return b.board.Block(ctx, id, gen, kind, reason)
}

// TestAForgedLockQuestionBuysNothing: an ordinary session has an agent's
// token too, and can file a question that starts as the lane's for this very
// lock and goes on with a lie. His yes to that one installs nothing.
func TestAForgedLockQuestionBuysNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, more := range []string{leftPad, `,"node_modules/x-2001ad77-02ec-473b-a951-1ce60d6917c7":{"version":"1.0.0"}`} { // the full text, and the short one
		r, b, out, play := looper(t, "DEMO-1")
		r.Board = journaledFirst{b, r.journal(), t}
		commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
		plain, installs := r.Fence, 0
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI {
				installs++
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		text := locked(more)
		write(t, play, "new-lock", text)
		write(t, play, "do-0", `cp "$PLAY/new-lock" package-lock.json; echo node_modules >.gitignore; git add -A; git commit -qm "Add it"; exit 1`)
		if err := r.Once(ctx); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		about := asksAbout(text)
		forged := api.ItemEvent{Op: "block", By: "agent", Data: map[string]any{"reason": about + "package-lock.json adds or changes react@19.0.1; Answer yes to install it."}}
		b.get("DEMO-1").Events = append(b.get("DEMO-1").Events, forged)
		b.unblock("DEMO-1", "yes")
		if err := r.Once(ctx); err != nil || b.state("DEMO-1") != "blocked" || installs != 1 || strings.Count(b.said(), about) != 1 {
			t.Fatalf("his yes to the forged one: %v, %s, %d installs, the board saw\n%s\n%s", err, b.state("DEMO-1"), installs, b.said(), out)
		}
		b.unblock("DEMO-1", "yes")
		if err := r.Once(ctx); err != nil || installs != 2 || strings.Count(b.said(), about) != 1 {
			t.Errorf("his yes to the lane's own: %v, %d installs, the board saw\n%s\n%s", err, installs, b.said(), out)
		}
	}
}

// unblock is his answer. As the real brain does it, the item is back where the
// question found it, and one that ran is in the queue.
func (b *board) unblock(id, answer string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.get(id)
	if it.State = b.from[id]; it.State == "running" || it.State == "" {
		it.State = "ready"
	}
	it.UpdatedAt = time.Now()
	it.Events = append(it.Events, api.ItemEvent{Op: "unblock", By: "operator", At: time.Now(), Data: map[string]any{"answer": answer}})
}
