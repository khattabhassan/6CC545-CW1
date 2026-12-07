package httpapi

// Week 7 file content API backed by the node's single storage.Store.
//
//	GET  /v1/files          committed metadata, sorted by name
//	PUT  /v1/files/{name}   upload; Content-Length = expected size,
//	                        X-Content-SHA256 = expected SHA-256 (64 hex)
//	GET  /v1/files/{name}   download one committed version
//
// The handler never writes to the final path itself: Store.Put verifies size
// and digest in a private temp file and commits atomically. onCommitted runs
// only after a successful commit (it publishes file.added).

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"

	"example.edu/6cc545/cw1/internal/storage"
)

// DigestHeader carries the expected (upload) or actual (download) SHA-256.
const DigestHeader = "X-Content-SHA256"

// FileStore is the subset of *storage.Store used by the handlers.
type FileStore interface {
	Put(ctx context.Context, name string, r io.Reader, size int64, sha string) (storage.Metadata, error)
	Open(name string) (io.ReadCloser, storage.Metadata, error)
	Snapshot() ([]storage.Metadata, error)
	MaxBytes() int64
}

// Deleter is implemented by stores that support DELETE /v1/files/{name}.
// With Week 10 sync the delete is a versioned tombstone that reaches every node.
type Deleter interface {
	Delete(ctx context.Context, name string) error
}

// fileView is the JSON shape of committed metadata (CW1 field names).
type fileView struct {
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	ModifiedUnix int64  `json:"modified_unix"`
}

// FileList serves GET /v1/files from the store (the same data gRPC serves).
func FileList(s FileStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			ErrorJSON(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		list, err := s.Snapshot()
		if err != nil {
			ErrorJSON(w, http.StatusInternalServerError, "catalogue_error")
			return
		}
		out := make([]fileView, 0, len(list))
		for _, m := range list {
			out = append(out, fileView{Name: m.Name, Size: m.Size, SHA256: m.SHA256})
		}
		WriteJSON(w, http.StatusOK, out)
	}
}

// StatusForStoreError maps storage errors to HTTP status and label.
func StatusForStoreError(err error) (int, string) {
	var tooBig *http.MaxBytesError
	switch {
	case errors.Is(err, storage.ErrInvalidName):
		return http.StatusBadRequest, "invalid_name"
	case errors.Is(err, storage.ErrInvalidClaim):
		return http.StatusBadRequest, "invalid_size_or_digest"
	case errors.Is(err, storage.ErrTooLarge), errors.As(err, &tooBig):
		return http.StatusRequestEntityTooLarge, "too_large"
	case errors.Is(err, storage.ErrIntegrity):
		return http.StatusUnprocessableEntity, "integrity_mismatch"
	case errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusRequestTimeout, "cancelled"
	}
	return http.StatusInternalServerError, "storage_error"
}

// FileContent serves GET, PUT and DELETE /v1/files/{name}.
func FileContent(s FileStore, onCommitted func(storage.Metadata) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		switch r.Method {
		case http.MethodGet:
			rc, m, err := s.Open(name)
			if err != nil {
				code, label := StatusForStoreError(err)
				ErrorJSON(w, code, label)
				return
			}
			defer rc.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", strconv.FormatInt(m.Size, 10))
			w.Header().Set(DigestHeader, m.SHA256)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, rc)
		case http.MethodPut:
			if err := storage.ValidateName(name); err != nil {
				ErrorJSON(w, http.StatusBadRequest, "invalid_name")
				return
			}
			if r.ContentLength < 0 {
				ErrorJSON(w, http.StatusLengthRequired, "content_length_required")
				return
			}
			if r.ContentLength > s.MaxBytes() {
				ErrorJSON(w, http.StatusRequestEntityTooLarge, "too_large")
				return
			}
			sha := r.Header.Get(DigestHeader)
			if sha == "" {
				ErrorJSON(w, http.StatusBadRequest, "missing_"+DigestHeader)
				return
			}
			// MaxBytesReader is a second bound in case the transport lies.
			body := http.MaxBytesReader(w, r.Body, s.MaxBytes()+1)
			m, err := s.Put(r.Context(), name, body, r.ContentLength, sha)
			if err != nil {
				code, label := StatusForStoreError(err)
				ErrorJSON(w, code, label)
				return
			}
			resp := map[string]any{"file": fileView{Name: m.Name, Size: m.Size, SHA256: m.SHA256}}
			if onCommitted != nil {
				resp["event"] = onCommitted(m)
			}
			WriteJSON(w, http.StatusCreated, resp)
		case http.MethodDelete:
			d, ok := s.(Deleter)
			if !ok {
				w.Header().Set("Allow", "GET, PUT")
				ErrorJSON(w, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			if err := d.Delete(r.Context(), name); err != nil {
				code, label := StatusForStoreError(err)
				ErrorJSON(w, code, label)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Allow", "GET, PUT, DELETE")
			ErrorJSON(w, http.StatusMethodNotAllowed, "method_not_allowed")
		}
	}
}
