// Package server serves the JSON API and the embedded UI.
package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/rhapsody008/zy-ndk-demo/internal/info"
	"github.com/rhapsody008/zy-ndk-demo/internal/photos"
	"github.com/rhapsody008/zy-ndk-demo/web"
)

const (
	maxCommentChars = 500
	maxAuthorChars  = 60
	// multipartOverhead is the slack allowed on top of the image for the form
	// fields and the multipart boundaries.
	multipartOverhead = 1 << 20
)

// Server holds the handler set.
type Server struct {
	BasePath string // URL prefix such as "/ndkdemo"; "" serves at the root
	DataDir  string
	Log      *slog.Logger
	Info     *info.Gatherer
	Photos   *photos.Store
}

// Handler returns the routing tree for the app. App routes live under
// BasePath (behind an Ingress path); the probes stay at the root for the kubelet.
// Routes are registered with the prefix rather than stripped, so ServeMux's own
// trailing-slash redirects keep the prefix.
func (s *Server) Handler() http.Handler {
	p := s.BasePath
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET "+p+"/api/info", s.handleInfo)
	mux.HandleFunc("GET "+p+"/api/photos", s.handleList)
	mux.HandleFunc("POST "+p+"/api/photos", s.handleCreate)
	mux.HandleFunc("GET "+p+"/api/photos/{id}/image", s.handleImage)
	mux.Handle("GET "+p+"/static/", http.StripPrefix(p+"/static/", http.FileServer(http.FS(web.FS))))
	mux.HandleFunc("GET "+p+"/{$}", s.handleIndex)
	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	body, err := web.FS.ReadFile("index.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(body)
}

// handleReady reports ready only when DATA_DIR is writable.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	f, err := os.CreateTemp(s.DataDir, ".readyz-*")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	_, _ = io.WriteString(w, "ready\n")
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	in := s.Info.Gather(r.Context())
	in.Photos, in.PhotoBytes = s.Photos.Stats()
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	list, err := s.Photos.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"photos": list})
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, photos.MaxImageBytes+multipartOverhead)
	if err := r.ParseMultipartForm(photos.MaxImageBytes + multipartOverhead); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()

	file, _, err := r.FormFile("photo")
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("a photo file is required"))
		return
	}
	defer file.Close()
	img, err := io.ReadAll(io.LimitReader(file, photos.MaxImageBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(img) > photos.MaxImageBytes {
		writeError(w, http.StatusRequestEntityTooLarge, errors.New("photo is larger than 10 MB"))
		return
	}

	comment := strings.TrimSpace(r.FormValue("comment"))
	if comment == "" || utf8.RuneCountInString(comment) > maxCommentChars {
		writeError(w, http.StatusBadRequest, errors.New("a comment of 1-500 characters is required"))
		return
	}
	author := strings.TrimSpace(r.FormValue("author"))
	if utf8.RuneCountInString(author) > maxAuthorChars {
		writeError(w, http.StatusBadRequest, errors.New("the author is limited to 60 characters"))
		return
	}

	in := s.Info.Gather(r.Context())
	p, err := s.Photos.Save(img, comment, author, photos.Provenance{
		Cluster:   in.ClusterName,
		ClusterID: in.ClusterID,
		Node:      in.PodNode,
		Pod:       in.PodName,
		PVC:       in.PVC,
		PVCUID:    in.PVCUID,
		PV:        in.PV,
	})
	switch {
	case errors.Is(err, photos.ErrUnsupportedType):
		writeError(w, http.StatusUnsupportedMediaType, errors.New("only JPEG, PNG, WebP and GIF images are accepted"))
		return
	case err != nil:
		s.Log.Error("save photo", "err", err)
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleImage(w http.ResponseWriter, r *http.Request) {
	_, path, err := s.Photos.Get(r.PathValue("id"))
	if errors.Is(err, photos.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeFile(w, r, path)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
