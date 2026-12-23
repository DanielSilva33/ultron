package api

// MainGatePath takes and reads gate runs of a project's main branch.
const MainGatePath = "/v1/gate/main"

type MainGateRequest struct {
	Project string   `json:"project"`
	SHA     string   `json:"sha"`
	Check   string   `json:"check"`
	Outcome string   `json:"outcome"`
	Seconds int64    `json:"seconds"`
	Tail    []string `json:"tail,omitempty"`
}

// MainGateResponse: Outcome is the sha's stored verdict. Count is how many
// commits of main the check was red at, set only by a post that counted.
type MainGateResponse struct {
	Outcome string `json:"outcome"`
	Fresh   bool   `json:"fresh"`
	Count   int64  `json:"count,omitempty"`
	Item    string `json:"item,omitempty"`
	Filed   bool   `json:"filed,omitempty"`
	Held    string `json:"held,omitempty"`
}

// MainGateStatus is the green or red verdict each check has at the sha, and
// the check names the brain takes for the project.
type MainGateStatus struct {
	Checks   []string          `json:"checks"`
	Outcomes map[string]string `json:"outcomes"`
}
