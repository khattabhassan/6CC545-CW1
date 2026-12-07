package httpapi

import (
	"errors"
	"example.edu/6cc545/cw1/internal/model"
	"example.edu/6cc545/cw1/internal/state"
	"net/http"
)

func Peers(s *state.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			WriteJSON(w, http.StatusOK, s.Snapshot())
		case http.MethodPost:
			var p model.Peer // a fresh value for each request
			if err := DecodeOne(w, r, &p); err != nil {
				RejectInput(w, err) // reuses the Week 2 decoder: 415 / 413 / 400
				return
			}
			if err := s.Add(p); err != nil {
				if errors.Is(err, state.ErrDuplicate) {
					ErrorJSON(w, http.StatusConflict, "duplicate_peer")
					return
				}
				ErrorJSON(w, http.StatusBadRequest, "invalid_peer")
				return
			}
			WriteJSON(w, http.StatusCreated, p)
		default:
			w.Header().Set("Allow", "GET, POST")
			ErrorJSON(w, http.StatusMethodNotAllowed, "method_not_allowed")
		}
	}
}
func Files(c *state.Catalog) http.HandlerFunc { return FilesWithRegistration(c, nil) }

// FilesWithRegistration adds Week 6 metadata registration: POST a FileMetadata
// object; after it is stored in the catalogue, onAdded runs (it publishes the
// file.added METADATA event; Week 7 moves the event to the storage commit).
// With onAdded == nil only GET is allowed, as in CW1.
func FilesWithRegistration(c *state.Catalog, onAdded func(model.FileMetadata) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			WriteJSON(w, 200, c.Snapshot())
		case r.Method == http.MethodPost && onAdded != nil:
			var f model.FileMetadata
			if err := DecodeOne(w, r, &f); err != nil {
				RejectInput(w, err)
				return
			}
			if err := c.Add(f); err != nil {
				if errors.Is(err, state.ErrExists) {
					ErrorJSON(w, http.StatusConflict, "duplicate_file")
					return
				}
				ErrorJSON(w, http.StatusBadRequest, "invalid_file_metadata")
				return
			}
			WriteJSON(w, http.StatusCreated, map[string]any{"file": f, "event": onAdded(f)})
		default:
			if onAdded != nil {
				w.Header().Set("Allow", "GET, POST")
			} else {
				w.Header().Set("Allow", "GET")
			}
			ErrorJSON(w, 405, "method_not_allowed")
		}
	}
}