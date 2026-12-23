package harvest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// ErrCap means the day's calls are spent: the pass stops, and the turns are
// read again on a later one.
var ErrCap = errors.New("harvest: the day's calls are spent")

const (
	claudeWall = 2 * time.Minute
	// claudeMode is the mode in which a tool runs only when the allow list
	// names it, and the list is empty.
	claudeMode = "default"
	// The answer goes through the schema's own tool: one turn calls it, one ends.
	claudeTurns = 3
	planLimit   = 95.0
)

// promptStatus is what the API answers to what a request holds. The other 4xx
// are about the login, the plan or the model's name: the turns wait.
var promptStatus = []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity}

// Usage is what one call cost, answered or not.
type Usage struct {
	ID     string // of the call's session
	At     time.Time
	Model  string // as the harness named it, else the alias
	Tokens int64
	Parts  lane.Used // zero when it was killed: Tokens is what is known
	Cost   float64
	Unsure bool // killed with a request open: what it used is not known
}

// Claude is the engine `claude`: one headless start for each prompt, with no
// tool, no MCP server, no settings file and no session kept, in a folder made
// empty for it. The prompt goes in on stdin; of what comes back only the
// result is passed on, and the caller holds it to the schema.
type Claude struct {
	// Fence is the command line that runs argv behind the fence, in dir.
	Fence func(dir string, argv ...string) []string
	Env   []string
	Model string // an alias: haiku
	Dir   string // the harvest folder: calls.json stands in it
	Work  string // where each call gets its empty folder; "" is work/ in Dir
	Cap   int    // calls a day
	// Hold says why no call may start now: a halt, a hold of the governor.
	Hold func() error
	Used func(Usage)

	Wall             time.Duration
	Limit5h, Limit7d float64 // a reading at or over either ends the call
	Now              func() time.Time
}

func claudeArgs(model, id, schema string) []string {
	return []string{"claude", "-p", "--model", model, "--restricted", "--tools", "", "--disallowed-tools", "Agent",
		"--strict-mcp-config", "--disable-slash-commands", "--permission-mode", claudeMode, "--permission-prompts", "none",
		"--no-session-persistence", "--session-id", id, "--json-schema", schema, "--output-format", "stream-json", "--verbose",
		"--settings", `{"disableAllHooks":true}`}
}

func (c *Claude) Extract(ctx context.Context, prompt string, schema []byte) ([]byte, error) {
	if c.Fence == nil || c.Hold == nil || c.Cap <= 0 || c.Model == "" || c.Dir == "" {
		return nil, errors.New("harvest: the claude engine needs a fence, a hold, a daily cap, a model and a folder")
	}
	if err := c.Hold(); err != nil {
		return nil, fmt.Errorf("harvest: held: %w", err)
	}
	work, err := c.empty()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	// Saved first: a call whose count was lost is one the cap never sees.
	if err := c.spend(); err != nil {
		return nil, err
	}
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	sid := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	var out []byte
	s := lane.Session{Argv: c.Fence(work, claudeArgs(c.Model, sid, string(schema))...), Env: c.Env, Dir: work, Brief: prompt,
		ID: sid, Mode: claudeMode, Wall: or(c.Wall, claudeWall), Idle: or(c.Wall, claudeWall), MaxTurns: claudeTurns,
		Limit5h: or(c.Limit5h, planLimit), Limit7d: or(c.Limit7d, planLimit), Now: c.Now,
		Judge: func(b []byte) (dlane.Exit, string) {
			out = slices.Clone(b)
			return dlane.ExitDone, ""
		}}
	o, err := s.Run(ctx)
	if c.Used != nil && (o.Tokens > 0 || o.Unsure) {
		c.Used(Usage{ID: sid, At: c.now(), Model: or(o.Model, c.Model), Parts: o.Used, Tokens: o.Tokens, Cost: o.Cost, Unsure: o.Unsure})
	}
	if err != nil {
		return nil, fmt.Errorf("harvest: claude did not start: %w", err)
	}
	switch {
	case o.Exit == dlane.ExitDone:
		return out, nil
	case o.Turns > 0 && (o.Exit == dlane.ExitCrash || o.Exit == dlane.ExitTimeout), slices.Contains(promptStatus, o.Status):
		// The model was there and did not finish, or the API would not read
		// it: this prompt would do it again.
		return nil, fmt.Errorf("%w: claude: %s", ErrAnswer, o.Exit)
	}
	return nil, fmt.Errorf("harvest: claude: %s", o.Exit) // o.Why may hold the text of a turn
}

func or[T comparable](v, d T) T {
	var zero T
	if v == zero {
		return d
	}
	return v
}

// empty makes the folder the call runs in. Nothing is put there.
func (c *Claude) empty() (string, error) {
	parent := or(c.Work, filepath.Join(c.Dir, "work"))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, fmt.Sprintf("call-%d-", os.Getpid())) // whose it is, for the sweep
}

func (c *Claude) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

type calls struct {
	Day   string `json:"day"`
	Calls int    `json:"calls"`
}

// spend counts one call against the day (UTC) and saves the count. A file
// that cannot be read spends nothing and starts nothing; a day ahead of the
// clock is kept, or setting the clock back would give the day again. The lock
// has a file of its own: calls.json is replaced at each write.
func (c *Claude) spend() error {
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(c.Dir, "calls.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // and with it the lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path, day := filepath.Join(c.Dir, "calls.json"), c.now().UTC().Format(time.DateOnly)
	var n calls
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &n)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("harvest: calls.json cannot be read")
	}
	if n.Day < day {
		n = calls{Day: day}
	}
	if n.Calls >= c.Cap {
		return ErrCap
	}
	n.Calls++
	if b, err = json.Marshal(n); err != nil {
		return err
	}
	return config.WriteSecret(path, b)
}
