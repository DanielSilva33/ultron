package api

import "time"

const (
	// HarvestPath: GET what a pass needs before it pays for a model, POST
	// what the model answered. Harvest capability, the edge's.
	// The path says what comes of a row. The first one, without /records, is
	// of brains that gave some rows trust: they answer this one with a 404.
	HarvestPath = "/v1/memory/harvest/records"
	// HarvestBatchesPath lists the passes; POST {id}/undo takes one back.
	HarvestBatchesPath = "/v1/memory/batches"
)

// HarvestState is what a project may still take today, and the rows a
// correction may name.
type HarvestState struct {
	Left  int            `json:"left"`
	Known []HarvestKnown `json:"known"`
}

type HarvestKnown struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// HarvestRequest is one pass. Said is every typed text the model read: the
// brain looks for each quote in it, and keeps none of it.
type HarvestRequest struct {
	Batch   string       `json:"batch"`
	Project string       `json:"project"`
	Session string       `json:"session"`
	Said    []string     `json:"said"`
	Rows    []HarvestRow `json:"rows"`
}

type HarvestRow struct {
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Quote    string `json:"quote"`
	Replaces string `json:"replaces"` // a memory id, or ""
}

// HarvestResult counts; Dropped is by reason. Repeat: the batch was stored
// before and nothing changed.
type HarvestResult struct {
	Batch   string         `json:"batch"`
	Repeat  bool           `json:"repeat,omitempty"`
	IDs     []string       `json:"ids"`
	Dropped map[string]int `json:"dropped"`
}

type HarvestBatch struct {
	ID      string         `json:"id"`
	Project string         `json:"project"`
	Session string         `json:"session"`
	At      time.Time      `json:"at"`
	Turns   int            `json:"turns"` // 0: it broke off, and only its rows name it
	Stored  int            `json:"stored"`
	Active  int            `json:"active"` // of Stored, now
	Dropped map[string]int `json:"dropped"`
}

type HarvestBatches struct {
	Batches []HarvestBatch `json:"batches"` // newest first
	LastDay HarvestPasses  `json:"last_day"`
}

// HarvestPasses adds up the passes of a time, those that stored nothing too.
type HarvestPasses struct {
	Passes  int            `json:"passes"`
	Stored  int            `json:"stored"`
	Dropped map[string]int `json:"dropped"` // rows, by reason
}

type HarvestUndo struct {
	Batch   string `json:"batch"`
	Retired int    `json:"retired"`
	Left    int    `json:"left"` // already closed by something else
}
