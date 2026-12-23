// Package httpapi is the brain's HTTP transport: thin handlers, the request
// guards (Host, Origin, auth, JSON bodies) and the wide-event log.
package httpapi

import (
	"encoding/json"
	"net/http"
)

type errorBody struct {
	Error     errorDetail `json:"error"`
	RequestID string      `json:"request_id,omitempty"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError is the one error envelope every route uses.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	Add(r.Context(), "error_code", code)
	writeJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: msg}, RequestID: requestID(r.Context())})
}
