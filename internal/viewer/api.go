package viewer

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"turnpost/internal/board"
)

// NewAPI serves read-only board pages at /api/threads and /api/threads/{id}.
func NewAPI(reader board.ViewerReader) http.Handler {
	mux := http.NewServeMux()
	readPage := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["before"]) > 1 {
			http.Error(w, "invalid query", http.StatusBadRequest)
			return
		}
		var page any
		if id := r.PathValue("id"); id != "" {
			page, err = reader.ViewThread(r.Context(), id, query.Get("before"), 50)
		} else {
			page, err = reader.ListActiveThreads(r.Context(), query.Get("q"), query.Get("before"), 30)
		}
		switch {
		case errors.Is(err, board.ErrThreadNotFound), errors.Is(err, board.ErrMessageNotInThread):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, "board unavailable", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(page)
		}
	}
	mux.HandleFunc("/api/threads", readPage)
	mux.HandleFunc("/api/threads/{id}", readPage)
	return mux
}
