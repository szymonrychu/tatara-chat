package httpapi

import (
	"encoding/json"
	"net/http"
)

// errorEnvelope is the unified JSON error body for all API error responses.
// It matches the chat package's errorBody shape so clients see one contract.
type errorEnvelope struct {
	Error string `json:"error"`
	Field string `json:"field,omitempty"`
	Hint  string `json:"hint,omitempty"`
}

// WriteError writes a JSON error envelope with the given status code and message.
func WriteError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorEnvelope{Error: msg})
}
