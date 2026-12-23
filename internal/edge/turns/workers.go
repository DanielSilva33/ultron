package turns

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Words is the final answer of a session the lane opened.
type Words struct {
	Folder        string // the project's own; the gate judges it as it does a session's cwd
	Item, Session string
	At            time.Time
	Text          string
}

func workersPath(dir string) string { return filepath.Join(dir, "workers.json") }

// workers sends the answers no pass has sent. They take the path of any
// turn: the gate, the sanitizer and the brain's own check. What is sent is
// kept by session; a lost list only costs a repeat, which the brain drops.
func (p *Pass) workers(ctx context.Context, gate Gate, maxTS time.Time, total *Stats) error {
	if p.Workers == nil || p.Typed { // what a worker says was typed by nobody
		return nil
	}
	said, err := p.Workers()
	if err != nil {
		return pathless(err)
	}
	sent := map[string]bool{}
	b, err := os.ReadFile(workersPath(p.Dir))
	if err == nil {
		_ = json.Unmarshal(b, &sent)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return pathless(err)
	}
	st, done := newStats(p.Dry), map[string]bool{}
	var rows []api.TurnRow
	for _, w := range said {
		if sent[w.Session] {
			done[w.Session] = true
			continue
		}
		if w.At.Before(p.Since) {
			continue
		}
		project, tier, ok := gate(w.Folder)
		if !ok {
			continue // asked again on each pass, so never counted: a tier may change
		}
		row, t, redacted, reason := build(cand{role: domain.TurnWorker, item: w.Item, session: w.Session, run: w.Session,
			ts: w.At.UTC().Format(time.RFC3339Nano), text: w.Text}, project, maxTS)
		done[w.Session] = true
		if reason != "" {
			st.Dropped[reason]++
			continue
		}
		st.Redacted += redacted
		if t.Status == domain.TurnQuarantined {
			st.Quarantined++
		}
		st.Projects[project]++
		st.Tiers[project] = tier
		st.Bytes += int64(len(row.Text))
		rows = append(rows, row)
	}
	if !p.Dry {
		for i := 0; i < len(rows); i += api.MaxTurns {
			part := rows[i:min(i+api.MaxTurns, len(rows))]
			res, err := p.Client.SendTurns(ctx, api.TurnsRequest{Turns: part})
			if err != nil {
				return err
			}
			st.Sent += len(part)
			st.Accepted += res.Accepted
			st.Duplicate += res.Duplicate
			if n := len(res.Rejected); n > 0 {
				st.Dropped["brain"] += n
			}
		}
	}
	total.add(st)
	if p.Dry || maps.Equal(done, sent) {
		return nil
	}
	return pathless(saveJSON(workersPath(p.Dir), done, false))
}
