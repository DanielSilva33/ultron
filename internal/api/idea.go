package api

// IdeasPath takes the owner's ideas; IdeasPath/{id}/cards the plan of one.
const IdeasPath = "/v1/ideas"

// IdeaRequest is an idea as the operator wrote it. Sending it is his ok for the cards
// made of it.
type IdeaRequest struct {
	Project string `json:"project"`
	Text    string `json:"text"` // 1 to 4000 characters
}

// IdeaCard is one card of a plan. After names the cards before it in the
// list that it waits for, from 1.
type IdeaCard struct {
	Title    string   `json:"title"`
	Goal     string   `json:"goal"`
	Accept   string   `json:"accept"`
	Touches  []string `json:"touches"`
	Priority int      `json:"priority"`
	After    []int    `json:"after"`
}

// IdeaPlanRequest files the cards of an idea, all or none. Class and Check
// come from code, never from the planner. Existing are open items of the
// project that already do a part of it. When one has no ok of its own nothing
// is filed: the idea is blocked on a question to the operator, and his bare yes gives it
// the idea's ok.
type IdeaPlanRequest struct {
	ClaimGen int64      `json:"claim_gen"`
	Class    string     `json:"class"`
	Check    string     `json:"check"`
	Cards    []IdeaCard `json:"cards"`
	Existing []string   `json:"existing"`
}

type IdeaPlanResponse struct {
	State string   `json:"state"` // the idea's
	Cards []string `json:"cards"` // their ids, in the order of the request
}
