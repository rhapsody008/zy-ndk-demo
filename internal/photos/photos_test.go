package photos

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func TestSaveWritesImageThenMetadata(t *testing.T) {
	s := newStore(t)
	img := pngBytes(t)
	p, err := s.Save(img, "first photo", "zy", Provenance{Cluster: "demo-a", Pod: "pod-1", PVCUID: "uid-1"})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("directory holds %v, want exactly the image and its metadata", names)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp file %s was left behind", e.Name())
		}
	}

	body, err := os.ReadFile(filepath.Join(s.dir, p.ID+".json"))
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	var stored Photo
	if err := json.Unmarshal(body, &stored); err != nil {
		t.Fatalf("parse metadata: %v", err)
	}
	if stored.Comment != "first photo" || stored.Author != "zy" || stored.Provenance.Pod != "pod-1" {
		t.Errorf("stored record = %+v", stored)
	}
	if stored.ContentType != "image/png" || stored.Size != int64(len(img)) || len(stored.SHA256) != 64 {
		t.Errorf("content type %q, size %d, sha %q", stored.ContentType, stored.Size, stored.SHA256)
	}
	// Verified is computed on every list, never written to the volume.
	if strings.Contains(string(body), "verified") {
		t.Errorf("metadata stores a verified field: %s", body)
	}

	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Verified {
		t.Fatalf("List = %+v, want one verified photo", list)
	}
}

func TestSaveRejectsNonImage(t *testing.T) {
	s := newStore(t)
	if _, err := s.Save([]byte("just text"), "x", "", Provenance{}); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("Save(text) error = %v, want ErrUnsupportedType", err)
	}
}

func TestListNewestFirst(t *testing.T) {
	s := newStore(t)
	img := pngBytes(t)
	var ids []string
	for _, comment := range []string{"one", "two", "three"} {
		p, err := s.Save(img, comment, "", Provenance{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
		time.Sleep(2 * time.Millisecond) // ids sort by timestamp
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("List returned %d photos, want 3", len(list))
	}
	for i, p := range list {
		want := ids[len(ids)-1-i]
		if p.ID != want {
			t.Errorf("position %d is %s, want %s (newest first)", i, p.ID, want)
		}
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	s := newStore(t)
	img := pngBytes(t)
	p, err := s.Save(img, "keep this honest", "", Provenance{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, p.ID+".png")
	// Rewrite the image behind the app's back, as a bad restore would.
	if err := os.WriteFile(path, append(img, 0x00), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("List returned %d photos, want 1", len(list))
	}
	if list[0].Verified {
		t.Fatal("tampered image still reports verified")
	}
}

func TestRejectsMalformedID(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{"", "../etc/passwd", "20260101T000000.000000000Z-zzzzzzzz", "not-an-id"} {
		if _, _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) error = %v, want ErrNotFound", id, err)
		}
	}
}

func TestListIgnoresOrphansAndTempFiles(t *testing.T) {
	s := newStore(t)
	for _, name := range []string{"20260101T000000.000000000Z-aaaaaaaa.png", "half-written.json.123.tmp"} {
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("List returned %+v, want nothing", list)
	}
}
