package backup

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// PieceSize is the most one piece can hold. Only the last piece of a file is
// smaller.
const PieceSize = pieceSize

// Accept saves a snapshot another computer made, after checking that it is
// sound and that all of its content arrived.
func (s *Store) Accept(snap Snapshot) (Snapshot, error) {
	previous, err := s.Latest(snap.Device, snap.Source)
	if err != nil {
		return Snapshot{}, err
	}
	checked := map[string]bool{}
	for _, f := range previous {
		checked[fingerprint(f)] = true
	}
	seen := make(map[string]bool, len(snap.Files))
	for _, f := range snap.Files {
		if !fs.ValidPath(f.Path) || f.Path == "." || strings.Contains(f.Path, "\x00") || seen[f.Path] {
			return Snapshot{}, fmt.Errorf("%q is not a usable file name", f.Path)
		}
		seen[f.Path] = true
		if f.Size < 0 || int64(len(f.Pieces)) != (f.Size+pieceSize-1)/pieceSize {
			return Snapshot{}, fmt.Errorf("%s has the wrong length", f.Path)
		}
		if !checked[fingerprint(f)] && !s.complete(f) {
			return Snapshot{}, fmt.Errorf("%s did not arrive completely", f.Path)
		}
	}
	return s.saveChanged(snap)
}

func fingerprint(f File) string {
	var b strings.Builder
	for _, id := range f.Pieces {
		b.WriteString(string(id))
	}
	return b.String()
}

// safePath is for names of files that YourBook makes itself. It accepts only names that stay inside a folder on every system.
func safePath(path string) bool {
	return path != "" && path != "." && !strings.ContainsAny(path, "\\\x00") && filepath.IsLocal(filepath.FromSlash(path))
}

// Reader reads a stored file from any position, as players of long videos need.
type Reader struct {
	get   func(PieceID) ([]byte, error)
	file  File
	at    int64
	index int64 // of the piece in hand
	piece []byte
}

// Open reads a file's content.
func (s *Store) Open(f File) *Reader { return OpenWith(s.Get, f) }

// OpenWith is the same for pieces that come from anywhere.
func OpenWith(get func(PieceID) ([]byte, error), f File) *Reader {
	return &Reader{get: get, file: f, index: -1}
}

// Complete reports whether a file has the right length and all its content is
// here.
func (s *Store) Complete(f File) bool {
	return f.Size > 0 && int64(len(f.Pieces)) == (f.Size+pieceSize-1)/pieceSize && s.complete(f)
}

func (r *Reader) Read(p []byte) (int, error) {
	if r.at >= r.file.Size {
		return 0, io.EOF
	}
	index := r.at / pieceSize
	if index >= int64(len(r.file.Pieces)) {
		return 0, io.ErrUnexpectedEOF
	}
	if index != r.index {
		piece, err := r.get(r.file.Pieces[index])
		if err != nil {
			return 0, err
		}
		r.piece, r.index = piece, index
	}
	offset := r.at % pieceSize
	if offset >= int64(len(r.piece)) {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, r.piece[offset:])
	r.at += int64(n)
	return n, nil
}

// Seek moves to another position.
func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.at
	case io.SeekEnd:
		offset += r.file.Size
	}
	if offset < 0 {
		return 0, errors.New("seek before the start")
	}
	r.at = offset
	return offset, nil
}

const cacheDir = "cache"

// Cached returns something made from stored content, such as a small picture,
// making it the first time. It can always be made again, so it is not copied.
func (s *Store) Cached(name string, create func() ([]byte, error)) ([]byte, error) {
	if !safePath(name) {
		return nil, errors.New("bad name")
	}
	name = cacheDir + "/" + name
	if data, err := s.readSealed(name); err == nil {
		return data, nil
	}
	data, err := create()
	if err != nil {
		return nil, err
	}
	// The backup may be moving to another folder meanwhile. Making folders the
	// usual way would leave a new, nearly empty one at the old place.
	dir := s.dir
	for part := range strings.SplitSeq(path.Dir(name), "/") {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, 0o700); errors.Is(err, fs.ErrNotExist) {
			return data, nil // it is made again at the new place
		} else if err != nil && !errors.Is(err, fs.ErrExist) {
			return data, err
		}
	}
	err = replaceFile(dir, filepath.Join(s.dir, filepath.FromSlash(name)), s.seal(name, data))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return data, err
}
