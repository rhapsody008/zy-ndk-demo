// Package photos stores photo files and their metadata on the PVC. The image is
// written first and the metadata last, so the presence of a metadata file means
// the record is complete; a half-written record is never listed.
package photos

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxImageBytes is the upload limit for one photo.
const MaxImageBytes = 10 << 20

var (
	// ErrNotFound is returned for an unknown or malformed photo id.
	ErrNotFound = errors.New("photo not found")
	// ErrUnsupportedType is returned for an upload that is not an image.
	ErrUnsupportedType = errors.New("unsupported image type")

	// idPattern is deliberately strict: it is the only path validation needed.
	idPattern = regexp.MustCompile(`^\d{8}T\d{6}\.\d{9}Z-[0-9a-f]{8}$`)

	extensions = map[string]string{
		"image/jpeg": ".jpg",
		"image/png":  ".png",
		"image/webp": ".webp",
		"image/gif":  ".gif",
	}
)

// Provenance records where a photo was written.
type Provenance struct {
	Cluster   string `json:"cluster"`
	ClusterID string `json:"cluster_id"`
	Node      string `json:"node"`
	Pod       string `json:"pod"`
	PVC       string `json:"pvc"`
	PVCUID    string `json:"pvc_uid"`
	PV        string `json:"pv"`
}

// Photo is one journal entry as stored in <id>.json.
type Photo struct {
	ID          string     `json:"id"`
	Comment     string     `json:"comment"`
	Author      string     `json:"author,omitempty"`
	ContentType string     `json:"content_type"`
	Size        int64      `json:"size"`
	SHA256      string     `json:"sha256"`
	CreatedAt   time.Time  `json:"created_at"`
	Provenance  Provenance `json:"provenance"`
}

// Listed is a photo as served: the stored record plus the checksum result, which
// is recomputed on every list and never written to the volume.
type Listed struct {
	Photo
	Verified bool `json:"verified"`
}

// Store keeps photos in one directory.
type Store struct {
	dir string

	mu     sync.Mutex
	cached map[string]verifyEntry
}

// verifyEntry is the last hash of an image, reusable while the file is unchanged.
type verifyEntry struct {
	size  int64
	mtime time.Time
	sha   string
}

// New returns a store rooted at dir, creating it if needed.
func New(dir string) (*Store, error) {
	dir = filepath.Join(dir, "photos")
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return nil, fmt.Errorf("create photo directory: %w", err)
	}
	return &Store{dir: dir, cached: map[string]verifyEntry{}}, nil
}

// Save writes img and its metadata. The content type is sniffed, never trusted
// from the client.
func (s *Store) Save(img []byte, comment, author string, prov Provenance) (*Photo, error) {
	contentType := http.DetectContentType(img)
	ext := extensions[contentType]
	if ext == "" {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedType, contentType)
	}
	now := time.Now().UTC()
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, fmt.Errorf("random id: %w", err)
	}
	sum := sha256.Sum256(img)
	p := &Photo{
		ID:          now.Format("20060102T150405.000000000Z") + "-" + hex.EncodeToString(suffix[:]),
		Comment:     comment,
		Author:      author,
		ContentType: contentType,
		Size:        int64(len(img)),
		SHA256:      hex.EncodeToString(sum[:]),
		CreatedAt:   now,
		Provenance:  prov,
	}

	if err := writeAtomic(filepath.Join(s.dir, p.ID+ext), img); err != nil {
		return nil, err
	}
	meta, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(filepath.Join(s.dir, p.ID+".json"), append(meta, '\n')); err != nil {
		return nil, err
	}
	return p, nil
}

// List returns every committed photo, newest first, with its checksum result.
func (s *Store) List() ([]Listed, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]Listed, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue // images without metadata are orphans, *.tmp are leftovers
		}
		p, err := s.meta(strings.TrimSuffix(name, ".json"))
		if err != nil {
			continue
		}
		out = append(out, Listed{Photo: *p, Verified: s.verify(p)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// Get returns the metadata and the image path for id.
func (s *Store) Get(id string) (*Photo, string, error) {
	p, err := s.meta(id)
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(s.dir, id+extensions[p.ContentType])
	if _, err := os.Stat(path); err != nil {
		return nil, "", fmt.Errorf("%w: the image for %s is gone", ErrNotFound, id)
	}
	return p, path, nil
}

// Stats returns the number of photos and the total image bytes.
func (s *Store) Stats() (count int, bytes int64) {
	list, err := s.List()
	if err != nil {
		return 0, 0
	}
	for _, p := range list {
		bytes += p.Size
	}
	return len(list), bytes
}

func (s *Store) meta(id string) (*Photo, error) {
	if !idPattern.MatchString(id) {
		return nil, ErrNotFound
	}
	body, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p Photo
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("parse metadata for %s: %w", id, err)
	}
	return &p, nil
}

// verify rehashes the image file, reusing the last result while the file is
// unchanged (same size and modification time).
func (s *Store) verify(p *Photo) bool {
	ext := extensions[p.ContentType]
	if ext == "" {
		return false
	}
	path := filepath.Join(s.dir, p.ID+ext)
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	s.mu.Lock()
	cached, ok := s.cached[p.ID]
	s.mu.Unlock()
	if ok && cached.size == st.Size() && cached.mtime.Equal(st.ModTime()) {
		return cached.sha == p.SHA256
	}

	body, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	s.mu.Lock()
	s.cached[p.ID] = verifyEntry{size: st.Size(), mtime: st.ModTime(), sha: sha}
	s.mu.Unlock()
	return sha == p.SHA256
}

// writeAtomic writes to a temp file in the same directory, fsyncs it and
// renames it into place, so a reader never sees a partial file.
func writeAtomic(path string, body []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer os.Remove(f.Name()) // no-op after a successful rename
	if _, err := f.Write(body); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("sync %s: %w", f.Name(), err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("rename into %s: %w", path, err)
	}
	return syncDir(filepath.Dir(path))
}

// syncDir fsyncs a directory so a completed rename survives a crash or a
// crash-consistent storage snapshot.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync dir %s: %w", dir, err)
	}
	return nil
}
