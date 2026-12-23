// Package turns stores the raw sanitized turns the edge pass reads from
// session transcripts. The edge already scanned them; nothing here trusts
// that: every row is checked again before it is stored.
package turns

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// ErrInvalid: the envelope is a 400.
var ErrInvalid = errors.New("invalid turns request")

type Store interface {
	// InsertTurns stores the rows whose uid is new and returns how many.
	InsertTurns(ctx context.Context, ts []domain.Turn) (int, error)
}

type Service struct {
	Store Store
	Now   func() time.Time
}

var (
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	idRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// Ingest checks each row on its own: a bad row is reported and skipped.
func (s Service) Ingest(ctx context.Context, req api.TurnsRequest) (api.TurnsResponse, error) {
	if len(req.Turns) > api.MaxTurns {
		return api.TurnsResponse{}, fmt.Errorf("%w: too many turns", ErrInvalid)
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	res := api.TurnsResponse{Rejected: []api.RejectedLine{}}
	var rows []domain.Turn
	for i, r := range req.Turns {
		t, reason := Check(r, now().Add(24*time.Hour))
		if reason != "" {
			res.Rejected = append(res.Rejected, api.RejectedLine{Index: i, Reason: reason})
			continue
		}
		if t.Status == domain.TurnQuarantined {
			res.Quarantined++
		}
		rows = append(rows, t)
	}
	if len(rows) == 0 {
		return res, nil
	}
	n, err := s.Store.InsertTurns(ctx, rows)
	if err != nil {
		return api.TurnsResponse{}, err
	}
	res.Accepted, res.Duplicate = n, len(rows)-n
	return res, nil
}

// Check is the one gate a turn passes before it is stored; the edge calls it
// too, so nothing it would refuse leaves the host. A reason is a fixed word,
// never the text.
func Check(r api.TurnRow, maxTS time.Time) (domain.Turn, string) {
	ts, err := time.Parse(time.RFC3339Nano, r.TS)
	switch {
	case !slugRe.MatchString(r.Project):
		return domain.Turn{}, "project"
	case !idRe.MatchString(r.Session) || !idRe.MatchString(r.Run):
		return domain.Turn{}, "id"
	case r.Seq < 0:
		return domain.Turn{}, "seq"
	case !validPair(r.Role, r.Origin):
		return domain.Turn{}, "role"
	case r.Role == domain.TurnWorker && !ident.IsItemID(r.Item) || r.Role != domain.TurnWorker && r.Item != "":
		return domain.Turn{}, "item"
	case err != nil || ts.After(maxTS) || ts.Year() < 2020:
		return domain.Turn{}, "ts"
	case strings.TrimSpace(r.Text) == "" || !utf8.ValidString(r.Text) || utf8.RuneCountInString(r.Text) > domain.MaxTurnText:
		return domain.Turn{}, "size"
	case strings.IndexFunc(r.Text, unprintable) >= 0:
		return domain.Turn{}, "control"
	case r.SHA != domain.TextSHA(r.Text):
		return domain.Turn{}, "sha"
	case HarnessBlock(r.Text):
		return domain.Turn{}, "harness"
	case scanner.ScanTalk(r.Text) != "":
		return domain.Turn{}, "secret"
	}
	t := domain.Turn{
		UID:     domain.TurnUID(r.Project, r.Role, ts.UTC().Format(time.RFC3339Nano), r.SHA),
		Project: r.Project, Session: r.Session, Run: r.Run, Seq: r.Seq,
		Role: r.Role, Origin: r.Origin, Status: domain.TurnActive, TS: ts.UTC(), Text: r.Text, SHA: r.SHA, Item: r.Item,
	}
	if domain.InjectionLint(r.Text) {
		t.Status = domain.TurnQuarantined
	}
	return t, ""
}

func validPair(role, origin string) bool {
	switch role {
	case domain.TurnHuman:
		return origin == domain.OriginTyped || origin == domain.OriginPasted
	case domain.TurnFinal, domain.TurnHandback, domain.TurnWorker:
		return origin == domain.OriginAgent
	}
	return false
}

func unprintable(r rune) bool {
	return r != '\n' && r != '\t' && scanner.Control(r) || scanner.Bidi(r)
}

// HarnessTags are the blocks a harness, a hook or a local command writes
// into a user message. None is a person's words.
var HarnessTags = slices.Concat([]string{"system-reminder", "user-prompt-submit-hook", "ide_selection", "ide_opened_file"},
	NoticeTags, MessageTags)

// NoticeTags open a user message that is a command or its output, or a
// task's report, from its first word to its last. The other harness blocks
// may stand before a person's words.
var NoticeTags = []string{
	"local-command-stdout", "local-command-stderr", "local-command-caveat", "command-name", "command-message", "command-args",
	"command-contents", "task-notification", "bash-input", "bash-stdout", "bash-stderr",
}

// MessageTags wrap what another agent or an outside channel sent into a
// session as a user message.
var MessageTags = []string{"teammate-message", "cross-session-message", "channel"}

// Withheld reports a stored text today's rules would not store as active: the
// rules it was stored under may be older.
func Withheld(text string) bool {
	return HarnessBlock(text) || domain.InjectionLint(text) || scanner.ScanTalk(text) != ""
}

// HarnessBlock reports a harness tag left in text, open or closed.
func HarnessBlock(text string) bool {
	low := strings.ToLower(text)
	for _, tag := range HarnessTags {
		if strings.Contains(low, "<"+tag) || strings.Contains(low, "</"+tag) {
			return true
		}
	}
	return false
}
