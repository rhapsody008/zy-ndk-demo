package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rhapsody008/zy-ndk-demo/internal/info"
	"github.com/rhapsody008/zy-ndk-demo/internal/photos"
)

func newTestServer(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := photos.New(dir)
	if err != nil {
		t.Fatalf("photos.New: %v", err)
	}
	srv := &Server{
		DataDir: dir,
		Log:     slog.New(slog.DiscardHandler),
		Info:    &info.Gatherer{DataDir: dir, ClusterName: "demo-a", PodName: "pod-1"},
		Photos:  store,
	}
	return srv.Handler(), dir
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func upload(t *testing.T, h http.Handler, img []byte, comment, author string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("photo", "photo")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(img)
	_ = mw.WriteField("comment", comment)
	_ = mw.WriteField("author", author)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/photos", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func listPhotos(t *testing.T, h http.Handler) []photos.Listed {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/photos", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/photos = %d", rec.Code)
	}
	var body struct{ Photos []photos.Listed }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode photos: %v", err)
	}
	return body.Photos
}

func TestProbes(t *testing.T) {
	h, _ := newTestServer(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, rec.Code)
		}
	}
}

func TestUploadListAndVerify(t *testing.T) {
	h, dir := newTestServer(t)
	img := pngBytes(t)

	rec := upload(t, h, img, "first photo", "zy")
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/photos = %d: %s", rec.Code, rec.Body)
	}
	var saved photos.Photo
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("decode created photo: %v", err)
	}
	if saved.Comment != "first photo" || saved.Author != "zy" || saved.Provenance.Cluster != "demo-a" {
		t.Errorf("saved photo = %+v", saved)
	}

	list := listPhotos(t, h)
	if len(list) != 1 || !list[0].Verified {
		t.Fatalf("list = %+v, want one verified photo", list)
	}

	// A bad restore flips one byte: the checksum stops matching.
	path := filepath.Join(dir, "photos", saved.ID+".png")
	if err := os.WriteFile(path, append(img, 0x00), 0o644); err != nil {
		t.Fatal(err)
	}
	if list := listPhotos(t, h); len(list) != 1 || list[0].Verified {
		t.Fatalf("tampered list = %+v, want one unverified photo", list)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/photos/"+saved.ID+"/image", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("GET image = %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

func TestUploadRejectsMissingCommentAndNonImage(t *testing.T) {
	h, _ := newTestServer(t)
	if rec := upload(t, h, pngBytes(t), "", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("empty comment = %d, want 400", rec.Code)
	}
	if rec := upload(t, h, []byte("just text"), "hello", ""); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text upload = %d, want 415", rec.Code)
	}
	if list := listPhotos(t, h); len(list) != 0 {
		t.Errorf("rejected uploads were stored: %+v", list)
	}
}

func TestNoDeleteRoute(t *testing.T) {
	h, _ := newTestServer(t)
	if rec := upload(t, h, pngBytes(t), "keep me", ""); rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/photos = %d", rec.Code)
	}
	saved := listPhotos(t, h)[0]

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/photos/"+saved.ID, nil))
	if rec.Code == http.StatusNoContent {
		t.Error("DELETE removed a photo, but deleting is no longer supported")
	}
	if list := listPhotos(t, h); len(list) != 1 {
		t.Errorf("photo disappeared after DELETE: %+v", list)
	}
}

func TestBasePath(t *testing.T) {
	dir := t.TempDir()
	store, err := photos.New(dir)
	if err != nil {
		t.Fatalf("photos.New: %v", err)
	}
	h := (&Server{
		BasePath: "/ndkdemo",
		DataDir:  dir,
		Log:      slog.New(slog.DiscardHandler),
		Info:     &info.Gatherer{DataDir: dir},
		Photos:   store,
	}).Handler()
	for path, want := range map[string]int{
		"/ndkdemo/":              http.StatusOK,
		"/ndkdemo/api/photos":    http.StatusOK,
		"/ndkdemo/static/app.js": http.StatusOK,
		"/ndkdemo":               http.StatusTemporaryRedirect,
		"/healthz":               http.StatusOK,
		"/readyz":                http.StatusOK,
		"/api/photos":            http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, want)
		}
	}
	// Trailing-slash redirects must stay under the prefix.
	for _, path := range []string{"/ndkdemo", "/ndkdemo/static"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if loc := rec.Header().Get("Location"); loc != path+"/" {
			t.Errorf("GET %s redirects to %q, want %q", path, loc, path+"/")
		}
	}
}
