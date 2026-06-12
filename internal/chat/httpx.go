package chat

import (
	"encoding/json"
	"errors"
	"net/http"
)

// maxNameBytes caps free-form name fields (room name, created_by, participant
// name) so they cannot grow unbounded.
const maxNameBytes = 256

// bodyEnvelopeHeadroom is the slack added on top of the configured message-body
// cap when limiting a whole request body. It covers the surrounding JSON (field
// names, ids, kind, target) so a body at the cap is not rejected by the reader.
const bodyEnvelopeHeadroom = 4 << 10

type errorBody struct {
	Error string `json:"error"`
	Field string `json:"field,omitempty"`
	Hint  string `json:"hint,omitempty"`
}

// decodeJSON caps the request body at maxBytes and decodes the JSON into dst.
// On an over-limit body it writes a 413; on malformed JSON it writes a 400 with
// hint. It returns false (after writing the error envelope) when decoding fails.
func decodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any, hint string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			WriteError(w, http.StatusRequestEntityTooLarge, "request body too large", "", "reduce the request size")
			return false
		}
		WriteError(w, http.StatusBadRequest, "invalid request body", "", hint)
		return false
	}
	return true
}

// WriteError writes a JSON error with an optional field and hint.
func WriteError(w http.ResponseWriter, status int, msg, field, hint string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Error: msg, Field: field, Hint: hint})
}

// WriteJSON serialises body as JSON with the given status.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
