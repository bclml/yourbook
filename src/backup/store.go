// Package backup keeps encrypted, versioned copies of folders. Nothing in a
// store is ever overwritten or deleted, so earlier versions always remain.
package backup

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/bclml/yourbook/src/store"
)

const (
	markerName    = "ownbook-backup"
	markerText    = "ownbook backup store v1"
	recoveryName  = "recovery.sealed"
	sectionName   = "section"
	piecesDir     = "pieces"
	snapshotsDir  = "snapshots"
	temporaryFile = ".writing-*"
)

// ErrWrongKey means the store belongs to someone else.
var ErrWrongKey = errors.New("this backup store belongs to a different identity, or is damaged")

var errDamaged = errors.New("is damaged")

// Store is a folder holding encrypted backups, normally on its own drive.
type Store struct {
	dir  string
	aead cipher.AEAD
	mac  []byte
	// Before is asked before new content is stored, and can refuse it.
	Before func(bytes int) error
}

// PieceID names a piece of file content. It is keyed, so that it reveals
// nothing about the content to whoever holds the store.
type PieceID string

// Create starts a store in an empty or missing folder.
func Create(dir string, key []byte) (*Store, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty", dir)
	}
	s, err := newStore(dir, key)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{piecesDir, snapshotsDir} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	// The marker goes last: a store with a marker is complete.
	return s, s.writeSealed(markerName, []byte(markerText))
}

// Open opens an existing store.
func Open(dir string, key []byte) (*Store, error) {
	s, err := newStore(dir, key)
	if err != nil {
		return nil, err
	}
	text, err := s.readSealed(markerName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s is not a YourBook backup store", dir)
	}
	if err != nil || string(text) != markerText {
		return nil, ErrWrongKey
	}
	return s, nil
}

func newStore(dir string, key []byte) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	encrypt, err := hkdf.Key(sha256.New, key, nil, "ownbook backup encrypt", 32)
	if err != nil {
		return nil, err
	}
	mac, err := hkdf.Key(sha256.New, key, nil, "ownbook backup name", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encrypt)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return &Store{dir: dir, aead: aead, mac: mac}, err
}

// Dir is the folder the store lives in.
func (s *Store) Dir() string { return s.dir }

// writeSealed encrypts data under a name. The name is authenticated, so a file
// that is swapped for another is detected.
func (s *Store) writeSealed(name string, data []byte) error {
	return writeFile(filepath.Join(s.dir, filepath.FromSlash(name)), s.seal(name, data))
}

func (s *Store) seal(name string, data []byte) []byte {
	return s.aead.Seal(nil, nil, data, []byte(name))
}

func (s *Store) readSealed(name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, filepath.FromSlash(name)))
	if err != nil {
		return nil, err
	}
	plain, err := s.aead.Open(nil, nil, data, []byte(name))
	if err != nil {
		return nil, fmt.Errorf("%s %w", name, errDamaged)
	}
	return plain, nil
}

// writeFile makes a file appear complete or not at all.
func writeFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return replaceFile(dir, path, data)
}

// replaceFile is writeFile for a folder that is there already.
func replaceFile(dir, path string, data []byte) error {
	f, err := os.CreateTemp(dir, temporaryFile)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = store.Again(func() error { return os.Rename(f.Name(), path) })
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func pieceName(id PieceID) (string, error) {
	if raw, err := hex.DecodeString(string(id)); err != nil || len(raw) != sha256.Size {
		return "", errors.New("malformed piece name")
	}
	return piecesDir + "/" + string(id[:2]) + "/" + string(id), nil
}

// Has reports whether a piece is here.
func (s *Store) Has(id PieceID) bool {
	name, err := pieceName(id)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(s.dir, filepath.FromSlash(name)))
	return err == nil
}

// Put stores content once, however many files contain it.
func (s *Store) Put(_ context.Context, data []byte) (PieceID, bool, error) {
	h := hmac.New(sha256.New, s.mac)
	h.Write(data)
	id := PieceID(hex.EncodeToString(h.Sum(nil)))
	if s.Has(id) {
		return id, false, nil
	}
	if s.Before != nil {
		if err := s.Before(len(data)); err != nil {
			return "", false, err
		}
	}
	return id, true, s.writePiece(id, data)
}

// Size adds up the content that is stored.
func (s *Store) Size() (int64, error) {
	var sum int64
	err := filepath.WalkDir(filepath.Join(s.dir, piecesDir), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err == nil {
			sum += info.Size()
		}
		return nil
	})
	return sum, err
}

func (s *Store) writePiece(id PieceID, data []byte) error {
	name, err := pieceName(id)
	if err != nil {
		return err
	}
	return s.writeSealed(name, data)
}

// Get reads and verifies a piece.
func (s *Store) Get(id PieceID) ([]byte, error) {
	name, err := pieceName(id)
	if err != nil {
		return nil, err
	}
	return s.readSealed(name)
}

// SaveRecovery keeps the locked identity beside the backups, so a
// code and any one copy of the store are enough to start again.
func (s *Store) SaveRecovery(sealed []byte) error {
	return writeFile(filepath.Join(s.dir, recoveryName), sealed)
}

// LoadRecovery reads the locked identity. It needs no key.
func LoadRecovery(dir string) ([]byte, error) {
	return os.ReadFile(filepath.Join(dir, recoveryName))
}

// IDs lists the names of all snapshots, oldest first.
func (s *Store) IDs() ([]string, error) { return s.snapshotIDs() }

// snapshotIDs lists snapshots, oldest first.
func (s *Store) snapshotIDs() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, snapshotsDir))
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, e := range entries {
		if skip, _ := filepath.Match(temporaryFile, e.Name()); !skip && !e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// SaveSection keeps the small files that hold a person's friends and messages.
func (s *Store) SaveSection(files map[string][]byte) error {
	data, err := json.Marshal(files)
	if err != nil {
		return err
	}
	return s.writeSealed(sectionName, data)
}

// LoadSection returns what SaveSection kept.
func (s *Store) LoadSection() (map[string][]byte, error) {
	data, err := s.readSealed(sectionName)
	if err != nil {
		return nil, err
	}
	var files map[string][]byte
	err = json.Unmarshal(data, &files)
	return files, err
}

func randomSuffix() string { return rand.Text()[:8] }

// IsStore reports whether a folder is a backup store.
func IsStore(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, markerName))
	return err == nil
}
