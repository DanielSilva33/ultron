package domain

import "time"

// KindItem is the kind of a work item among what a search shows.
const KindItem = "item"

// ItemQuery is the item leg's OR query over one project.
type ItemQuery struct {
	Text    string
	IDs     []string // item ids the text names: these match whatever they say
	Project string
	Dropped bool // keep dropped items
	Limit   int
}

// ItemText is what an item says, and apart from it the operator's last
// answer to a question asked on it.
type ItemText struct {
	ID, Project, Title                string
	Goal, Context, Accept, OutOfScope string
	State                             ItemState
	Trust                             string // who wrote it
	Updated                           time.Time
	Answer                            string    // from the operator's own journal line, never from a text
	Answered                          time.Time // means something beside an Answer only
	Question                          string    // what Answer answers, from the journal; ItemText alone reads it
}

// NamedText is one text of an item under its name.
type NamedText struct{ Name, Text string }

// Texts is what the item itself says, the empty ones left out.
func (t ItemText) Texts() (out []NamedText) {
	for _, s := range []NamedText{{"goal", t.Goal}, {"context", t.Context}, {"accept", t.Accept}, {"out of scope", t.OutOfScope}} {
		if s.Text != "" {
			out = append(out, s)
		}
	}
	return out
}
