package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const (
	probeGood = 4 // of api.ProbePieces
	probeLow  = 3
	probeDays = 7 // the rule looks this far back
	probeMin  = 5 // days with enough pieces before it judges
)

// probeDay is one line of the history: what a probe found when it was asked.
// Asked again later the index has moved on, so nothing is recomputed.
type probeDay struct {
	Day      string `json:"day"` // the UTC day the pieces were indexed on
	Project  string `json:"project,omitempty"`
	Asked    int    `json:"asked"`
	Found    int    `json:"found"`
	Degraded string `json:"degraded,omitempty"`
}

func probesPath(home string) string { return filepath.Join(home, "probes.jsonl") }

func (d probeDay) judged() bool { return d.Asked >= api.ProbePieces }

func (d probeDay) text() string {
	s := fmt.Sprintf("%d of %d found", d.Found, d.Asked)
	switch {
	case d.Asked == 0:
		return "nothing was indexed that day"
	case !d.judged():
		s += ", too few pieces to judge"
	}
	if d.Degraded != "" {
		s += ", degraded (" + scanner.OneLine(d.Degraded, 32) + ")"
	}
	return s
}

func appendProbe(home string, d probeDay) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(probesPath(home), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	fi, err := f.Stat()
	if err == nil && fi.Size() > 0 {
		end := make([]byte, 1)
		if _, err = f.ReadAt(end, fi.Size()-1); err == nil && end[0] != '\n' { // a crash cut the last line
			b = append([]byte{'\n'}, b...)
		}
	}
	if err == nil {
		_, err = f.Write(b)
	}
	return errors.Join(err, f.Close())
}

// readProbes answers the last probeDays days, newest first, the last answer
// of each. A line cut by a crash is a day without an answer.
func readProbes(home, project string, now time.Time) (ds []probeDay, err error) {
	b, err := os.ReadFile(probesPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	first, last := now.UTC().AddDate(0, 0, -probeDays).Format(time.DateOnly), now.UTC().Format(time.DateOnly)
	byDay := map[string]probeDay{}
	for sc := bufio.NewScanner(bytes.NewReader(b)); sc.Scan(); {
		var d probeDay
		if json.Unmarshal(sc.Bytes(), &d) == nil && d.Project == project && d.Day >= first && d.Day < last {
			byDay[d.Day] = d
		}
	}
	for _, d := range byDay {
		ds = append(ds, d)
	}
	slices.SortFunc(ds, func(a, b probeDay) int { return strings.Compare(b.Day, a.Day) })
	return ds, nil
}

// probeCheck is `ultron doctor --probe`: ids and ranks, never a title. It
// keeps the day's counts for the report. The edge agent's c gets no ids.
func probeCheck(ctx context.Context, c *brainclient.Client, home, project string, now time.Time, out io.Writer) error {
	unlock, err := lockFile(probesPath(home)+".lock", errCheckBusy)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	p, err := c.Probe(ctx, project, now.AddDate(0, 0, -1))
	if err != nil {
		return err
	}
	if p.NoRoots { // no answer about the day, so no line in the history
		return errors.New("FAIL: the brain lists no index root, so every doc is hidden and there is nothing to probe; run ultron index")
	}
	d := probeDay{Day: p.Day, Project: project, Asked: len(p.Pieces), Found: p.Found, Degraded: p.Degraded}
	if withoutVectors(home, d.Degraded) {
		d.Degraded = "" // words alone are this home's choice
	}
	fmt.Fprintf(out, "probe %s UTC: %s\n", d.Day, d.text())
	for _, x := range p.Pieces {
		rank := "not found"
		if x.Rank > 0 {
			rank = fmt.Sprintf("#%d", x.Rank)
		}
		fmt.Fprintf(out, "  %-9s %s\n", rank, queryText(x.ID, false))
	}
	if err := appendProbe(home, d); err != nil {
		return fmt.Errorf("the probe history: %w", err)
	}
	if d.judged() && d.Found < probeLow {
		return fmt.Errorf("FAIL: the probe found %d of %d", d.Found, d.Asked)
	}
	return nil
}
