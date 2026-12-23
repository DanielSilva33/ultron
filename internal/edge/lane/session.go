package lane

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// Session is one headless start. Argv is the whole command line, the fence
// included; this code only reads the stream and decides when to kill.
type Session struct {
	Argv  []string
	Env   []string
	Dir   string
	Brief string // on stdin

	// What the first event must say, or nothing runs.
	ID    string
	Tools []string
	Mode  string

	Wall, Idle       time.Duration
	MaxTurns         int
	Limit5h, Limit7d float64 // a reading at or over either ends the session

	Stream  io.Writer                        // every line as it came
	Started func(pid int, born string) error // before the first line is read
	// Judge reads a successful result: the exit it means, and why. Nil reads a writer's.
	Judge func(out []byte) (dlane.Exit, string)
	Now   func() time.Time
	Grace time.Duration // SIGTERM to SIGKILL, 5 s when zero
}

// Result is what the worker's last message must be.
type Result struct {
	Status   string `json:"status"`
	Summary  string `json:"summary"`
	Question string `json:"question"`
}

// ResultSchema goes to --json-schema for the writer.
const ResultSchema = `{"type":"object","additionalProperties":false,"required":["status","summary"],"properties":{` +
	`"status":{"enum":["done","blocked","failed"]},"summary":{"type":"string","maxLength":400},"question":{"type":"string","maxLength":400}}}`

type Outcome struct {
	Exit    dlane.Exit
	Why     string
	Events  int
	Turns   int
	Tokens  int64
	Cost    float64
	Denials int
	Meter   dlane.Meter
	Model   string // as the harness named it at the start
	Used    Used   // of the result; zero without one
	Status  int    // the API's, when the harness ended on one of its errors
	Unsure  bool   // killed with a request open and none answered: what it used is not known
}

// Used is a session's tokens by how they are priced.
type Used struct{ Input, Output, CacheWrite, CacheRead int64 }

type event struct {
	Model     string            `json:"model"`
	Type      string            `json:"type"`
	Subtype   string            `json:"subtype"`
	SessionID string            `json:"session_id"`
	Tools     []string          `json:"tools"`
	MCP       []json.RawMessage `json:"mcp_servers"`
	Mode      string            `json:"permissionMode"`
	Message   struct {
		ID    string         `json:"id"`
		Usage map[string]any `json:"usage"`
	} `json:"message"`
	Turns   int               `json:"num_turns"`
	Cost    float64           `json:"total_cost_usd"`
	Denials []json.RawMessage `json:"permission_denials"`
	Usage   map[string]any    `json:"usage"`
	Output  json.RawMessage   `json:"structured_output"`
	Text    string            `json:"result"`
	Failed  bool              `json:"is_error"`
	Status  int               `json:"api_error_status"` // null when the API did not fail
	Error   string            `json:"error"`            // an assistant event's
	Limits  struct {
		Status  string                `json:"status"`
		Windows map[string]planWindow `json:"unifiedWindows"`
	} `json:"rate_limit_info"`
}

// planWindow is one window of the plan in a rate_limit_event, as claude
// 2.1.355 writes it: a fraction and unix seconds.
type planWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    int64    `json:"resetsAt"`
	Status      string   `json:"status"`
}

// Run starts the session and stays until its process group is gone. The
// error is for what kept it from starting; every ending is an Outcome.
func (s Session) Run(ctx context.Context) (Outcome, error) {
	var o Outcome
	now, grace := s.Now, s.Grace
	if now == nil {
		now = time.Now
	}
	if grace == 0 {
		grace = 5 * time.Second
	}
	r, w, err := os.Pipe()
	if err != nil {
		return o, err
	}
	defer r.Close()
	var stderr tail
	cmd := exec.Command(s.Argv[0], s.Argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = s.Dir, s.Env, strings.NewReader(s.Brief), w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Start()
	w.Close()
	if err != nil {
		return o, err
	}
	pid := cmd.Process.Pid
	// Asked before anything waits for the child: ps knows one that has ended
	// too, so no answer is a ps that failed. Without the start time no later
	// executor could end this group.
	born := Born(pid)
	if s.Started != nil && born == "" {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return o, fmt.Errorf("the session was ended at its start: ps gave no start time of process %d", pid)
	}
	killed := false
	var last *time.Timer
	kill := func(exit dlane.Exit, why string) {
		if killed {
			return
		}
		killed, o.Exit, o.Why = true, exit, why
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		last = time.AfterFunc(grace, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	}
	late := func(why string) {
		if killed {
			return
		}
		exit := dlane.ExitTimeout
		if o.Unsure = o.Turns == 0; o.Unsure { // no answer ever came: the connection, not the worker
			exit = dlane.ExitUnavailable
		}
		kill(exit, why)
	}
	lines, waited := make(chan []byte), make(chan struct{})
	go func() {
		defer close(lines)
		for br := bufio.NewReaderSize(r, 1<<16); ; {
			line, err := br.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_ = cmd.Wait() // ProcessState has it all
		// What it left in the background goes with it; what left the group
		// may still hold the pipe, and the reader must not wait on that.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		close(waited)
		time.Sleep(time.Second)
		r.Close()
	}()
	if s.Started != nil {
		if err := s.Started(pid, born); err != nil {
			kill(dlane.ExitRefused, "the start could not be journaled: "+err.Error())
		}
	}
	wall, idle := time.NewTimer(s.Wall), time.NewTimer(s.Idle)
	defer wall.Stop()
	defer idle.Stop()
	var (
		began, done, failed bool
		status              int    // of the API's error
		cause               string // the harness's word for it
		out                 []byte
		seen                = map[string]int64{} // tokens by message id
	)
	for open := true; open; {
		select {
		case <-ctx.Done():
			kill(dlane.ExitInterrupted, "the executor was told to stop")
			ctx = context.Background()
		case <-wall.C:
			late(fmt.Sprintf("no end after %s", s.Wall))
		case <-idle.C:
			late(fmt.Sprintf("no stream event for %s", s.Idle))
		case line, ok := <-lines:
			if !ok {
				open = false
				break
			}
			if s.Stream != nil {
				_, _ = s.Stream.Write(line)
			}
			if killed {
				break
			}
			var ev event
			if err := json.Unmarshal(line, &ev); err != nil {
				_, _ = stderr.Write(line) // stderr shares the pipe: no event, no sign of life
				break
			}
			idle.Reset(s.Idle)
			o.Events++
			switch {
			case ev.Type == "system" && ev.Subtype == "init" && !began:
				o.Model = ev.Model
				if why := s.initDiffers(ev); why != "" {
					kill(dlane.ExitRefused, "refused start: "+why)
				}
				began = true
			case !began && ev.Type != "system":
				kill(dlane.ExitRefused, "refused start: a "+ev.Type+" event came before init")
			case ev.Type == "assistant" && ev.Error != "":
				cause = ev.Error
			case ev.Type == "assistant" && ev.Message.ID != "":
				cause = "" // the harness got past it
				// One event per block, each with the message's usage so far.
				seen[ev.Message.ID] = max(seen[ev.Message.ID], tokens(ev.Message.Usage))
				if o.Turns = len(seen); o.Turns > s.MaxTurns {
					kill(dlane.ExitTimeout, fmt.Sprintf("over %d turns", s.MaxTurns))
				}
			case ev.Type == "rate_limit_event":
				m, read, rejected := ev.meter()
				if read {
					m.At = now()
					o.Meter = m
				}
				switch {
				case rejected:
					kill(dlane.ExitLimit, "the plan refused the request (rate limit)")
				case read && m.FiveHour >= s.Limit5h:
					kill(dlane.ExitLimit, fmt.Sprintf("5h at %.0f%%, the session ends at %.0f%%", m.FiveHour, s.Limit5h))
				case read && m.SevenDay >= s.Limit7d:
					kill(dlane.ExitLimit, fmt.Sprintf("7d at %.0f%%, the session ends at %.0f%%", m.SevenDay, s.Limit7d))
				}
			case ev.Type == "result":
				done, failed, status = true, ev.Failed || ev.Subtype != "success", ev.Status
				o.Cost, o.Denials = ev.Cost, len(ev.Denials)
				o.Tokens = tokens(ev.Usage)
				of := func(k string) int64 { return tokens(map[string]any{k: ev.Usage[k]}) }
				o.Used = Used{Input: of("input_tokens"), Output: of("output_tokens"), CacheWrite: of("cache_creation_input_tokens"), CacheRead: of("cache_read_input_tokens")}
				if out = []byte(ev.Output); len(out) == 0 {
					out = []byte(ev.Text)
				}
			}
		}
	}
	<-waited
	if last != nil {
		last.Stop()
	}
	if !done { // its result would have the total; the cost is only there
		for _, n := range seen {
			o.Tokens += n
		}
	}
	if killed {
		return o, nil
	}
	code := cmd.ProcessState.ExitCode()
	switch {
	case !done:
		o.Exit, o.Why = dlane.ExitCrash, fmt.Sprintf("exit %d with no result: %s", code, stderr.String())
	case failed:
		said := strings.TrimSpace(fmt.Sprintf("%s %s", strings.TrimPrefix(strconv.Itoa(status), "0"), or(oneLine(gaterun.Line(string(out)), 300), cause)))
		o.Status = status
		o.Exit, o.Why = failedAs(status, cause, o.Turns), "the harness reports an error: "+or(said, "it does not say which")
	default:
		judge := s.Judge
		if judge == nil {
			judge = readResult
		}
		if o.Exit, o.Why = judge(out); code != 0 && o.Exit != dlane.ExitCrash && o.Exit != dlane.ExitBlocked {
			o.Exit, o.Why = dlane.ExitCrash, fmt.Sprintf("exit %d with a result of %s", code, o.Exit)
		}
	}
	return o, nil
}

func tokens(usage map[string]any) (sum int64) {
	for _, k := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if n, ok := usage[k].(float64); ok {
			sum += int64(n)
		}
	}
	return sum
}

// failedAs is the exit of a session the harness ended with an error: what the
// API refused or failed is not the worker's doing. A network that is down gives
// no status: then no turn at all says it, or the harness's last word, unknown,
// which an answer after it would have cleared.
func failedAs(status int, cause string, turns int) dlane.Exit {
	switch {
	case status == 401 || status == 403 || cause == "authentication_failed" || cause == "billing_error":
		return dlane.ExitNoLogin
	case status == 429 || cause == "rate_limit":
		return dlane.ExitLimit
	case status >= 500 || cause == "server_error" || status == 0 && (turns == 0 || cause == "unknown"):
		return dlane.ExitUnavailable
	}
	return dlane.ExitCrash
}

func readResult(out []byte) (dlane.Exit, string) {
	var res Result
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	err := dec.Decode(&res)
	switch {
	case err != nil || !fits(res.Summary) || !fits(res.Question) || res.Status == "blocked" && strings.TrimSpace(res.Question) == "":
	case res.Status == "done":
		return dlane.ExitDone, res.Summary
	case res.Status == "blocked":
		return dlane.ExitBlocked, res.Question
	case res.Status == "failed":
		return dlane.ExitCrash, "the worker gave up: " + res.Summary
	}
	return dlane.ExitCrash, "the result is not of the schema"
}

// fits is the schema's bound on a free-text field, checked again here: the
// text goes to the board and into the next brief.
func fits(s string) bool {
	return utf8.RuneCountInString(s) <= 400 && !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\n' || r == 0x7f })
}

// initDiffers names the first thing in the init event that is not what was
// asked for. It holds whatever the flags came to mean.
func (s Session) initDiffers(ev event) string {
	// --json-schema adds the tool that takes the result.
	got, want := slices.Clone(ev.Tools), append(slices.Clone(s.Tools), "StructuredOutput")
	slices.Sort(got)
	slices.Sort(want)
	switch {
	case ev.SessionID != s.ID:
		return "the session id is not the one minted"
	case !slices.Equal(got, want):
		return fmt.Sprintf("tools are %q, asked for %q", got, want)
	case len(ev.MCP) > 0:
		return fmt.Sprintf("%d MCP servers are attached", len(ev.MCP))
	case ev.Mode != s.Mode:
		return fmt.Sprintf("permission mode is %q, asked for %q", ev.Mode, s.Mode)
	}
	return ""
}

// meter is the reading in a rate_limit_event. It counts only with both
// windows: half of one would pass the other's limit in silence.
func (ev event) meter() (m dlane.Meter, read, rejected bool) {
	five, week := ev.Limits.Windows["five_hour"], ev.Limits.Windows["seven_day"]
	rejected = ev.Limits.Status == "rejected" || five.Status == "rejected" || week.Status == "rejected"
	if five.Utilization == nil || week.Utilization == nil {
		return m, false, rejected
	}
	pct := func(f float64) float64 { return math.Round(f*1e4) / 1e2 } // 0.57 * 100 is under 57
	m.FiveHour, m.SevenDay = pct(*five.Utilization), pct(*week.Utilization)
	if five.ResetsAt > 0 {
		m.Resets = time.Unix(five.ResetsAt, 0).UTC()
	}
	if week.ResetsAt > 0 {
		m.Resets7d = time.Unix(week.ResetsAt, 0).UTC()
	}
	return m, true, rejected
}

// tail keeps the end of what a process wrote, on one line of whole words:
// half a secret passes every scan.
type tail struct {
	b    []byte
	cut  bool
	code []byte // npm's own word for what failed, which pages of help can follow
}

var npmCode = regexp.MustCompile(`npm error code \w+\s`)

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if m := npmCode.Find(t.b); m != nil {
		t.code = slices.Clone(m)
	}
	if len(t.b) > 400 {
		t.b, t.cut = t.b[len(t.b)-400:], true
	}
	return len(p), nil
}

func (t *tail) String() string {
	s := visible(strings.ToValidUTF8(string(t.b), "?"))
	if t.cut {
		s = s[max(0, strings.Index(s, " ")):]
	}
	if len(t.code) > 0 && !npmCode.MatchString(s+" ") {
		s = string(t.code) + s
	}
	return strings.Join(strings.Fields(s), " ")
}
