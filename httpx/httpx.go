// Package httpx holds the small JSON-over-HTTP helpers every API package
// shares (server/ and the capability packages such as daily/).
package httpx

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"squad/store"
	"squad/tools"
)

// WriteJSON writes v as the JSON response body.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ServerError logs err and answers 500 without leaking it.
func ServerError(w http.ResponseWriter, what string, err error) {
	log.Printf("%s: %v", what, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// QueryInt reads an integer query parameter, def when absent or malformed.
func QueryInt(r *http.Request, key string, def int) int {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

// PathInt reads a positive {id} path value, answering 400 when it is not one.
func PathInt(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// RecordError maps a record edit's error to its status: invalid input 400,
// missing 404, a newer edit in the way 409.
func RecordError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tools.ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, tools.ErrConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		ServerError(w, "records", err)
	}
}
