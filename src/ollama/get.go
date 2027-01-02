package ollama

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	unfinished = ".new"
	silence    = time.Minute // after this the connection is taken for dead
	tries      = 30          // in a row without anything new
)

// Between two tries.
var pause = 5 * time.Second

// Install downloads Ollama, checks it, and unpacks it. Most of it is for NVIDIA
// graphics cards, and stays out without one. Progress hears how much of the
// download is done; unpacking starts when it is 1.
func (e *Engine) Install(ctx context.Context, nvidia bool, progress func(float64)) error {
	f := here()
	if f.name == "" {
		return errors.New("Ollama isn't made for this computer")
	}
	if e.Installed() == Version {
		return nil
	}
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return err
	}
	archive := filepath.Join(e.dir, Version+"-"+f.name)
	if err := fetch(ctx, f, archive, progress); err != nil {
		return err
	}
	fresh := e.at(Version) + unfinished
	if err := errors.Join(os.RemoveAll(fresh), os.Mkdir(fresh, 0o700)); err != nil {
		return err
	}
	if err := unpack(ctx, archive, fresh, nvidia); err != nil {
		return errors.Join(fmt.Errorf("Ollama can't be unpacked: %w", err), os.RemoveAll(fresh))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.halt()
	if err := os.Rename(fresh, e.at(Version)); err != nil {
		return err
	}
	// What is left of older ones only takes room.
	old, _ := filepath.Glob(filepath.Join(e.dir, "*"))
	for _, p := range old {
		name := filepath.Base(p)
		if strings.HasPrefix(name, "program-") && p != e.at(Version) || strings.Contains(name, "-ollama") {
			_ = os.RemoveAll(p)
		}
	}
	return nil
}

// fetch goes on where it stopped, also after a restart, as it is a big file.
func fetch(ctx context.Context, f file, to string, progress func(float64)) error {
	part := to + ".part"
	if info, err := os.Stat(to); err == nil && info.Size() == f.size {
		progress(1)
		return nil
	}
	failed, before := 0, int64(-1)
	for {
		done, err := more(ctx, f, part, progress)
		if err == nil && done == f.size {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var disk *fs.PathError
		if errors.As(err, &disk) {
			return err // trying again doesn't make room
		}
		if failed++; done > before {
			failed, before = 0, done
		}
		if failed >= tries {
			return errors.New("Ollama can't be downloaded right now. Try again later; it goes on where it stopped")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
	in, err := os.Open(part)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(sum, in)
	if err = errors.Join(err, in.Close()); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != f.sum {
		return errors.Join(errors.New("the download of Ollama was damaged. Try again"), os.Remove(part))
	}
	return os.Rename(part, to)
}

// more adds to what is there, and tells how much there is then.
func more(ctx context.Context, f file, part string, progress func(float64)) (done int64, err error) {
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if done, err = out.Seek(0, io.SeekEnd); err != nil {
		return 0, err
	}
	if done == f.size {
		return done, nil
	}
	if done > f.size {
		done = 0
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := time.AfterFunc(silence, cancel)
	defer watch.Stop()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, from+f.name, nil)
	if err != nil {
		return done, err
	}
	r.Header.Set("User-Agent", "YourBook")
	if done > 0 {
		r.Header.Set("Range", fmt.Sprintf("bytes=%d-", done))
	}
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		return done, errors.New("no connection")
	}
	defer a.Body.Close()
	switch {
	case a.StatusCode == http.StatusOK:
		done = 0 // from the start
	case a.StatusCode == http.StatusPartialContent && done > 0 && strings.HasPrefix(a.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", done)):
	default:
		return done, fmt.Errorf("the answer was %s", a.Status)
	}
	if err := out.Truncate(done); err != nil {
		return done, err
	}
	if _, err := out.Seek(done, io.SeekStart); err != nil {
		return done, err
	}
	in, some := io.LimitReader(a.Body, f.size-done), make([]byte, 256<<10)
	for {
		n, err := in.Read(some)
		if n > 0 {
			watch.Reset(silence)
			if _, err := out.Write(some[:n]); err != nil {
				return done, err
			}
			done += int64(n)
			progress(float64(done) / float64(f.size))
		}
		if err == io.EOF {
			return done, nil
		}
		if err != nil {
			return done, errors.New("the connection broke")
		}
	}
}

// wanted leaves out what only NVIDIA graphics cards need.
func wanted(name string, nvidia bool) bool {
	return nvidia || !strings.Contains(strings.ToLower(name), "cuda")
}

func unpack(ctx context.Context, archive, to string, nvidia bool) error {
	// Nothing can be written outside this folder, whatever the archive says.
	root, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer root.Close()
	if strings.HasSuffix(archive, ".zip") {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer z.Close()
		for _, f := range z.File {
			if !wanted(f.Name, nvidia) || f.FileInfo().IsDir() {
				continue
			}
			in, err := f.Open()
			if err != nil {
				return err
			}
			if err := errors.Join(write(ctx, root, f.Name, 0o700, in), in.Close()); err != nil {
				return err
			}
		}
		return nil
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	var in io.Reader
	if strings.HasSuffix(archive, ".zst") {
		z, err := zstd.NewReader(file)
		if err != nil {
			return err
		}
		defer z.Close()
		in = z
	} else if in, err = gzip.NewReader(file); err != nil {
		return err
	}
	for t := tar.NewReader(in); ; {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if !wanted(name, nvidia) {
			continue
		}
		switch h.Typeflag {
		case tar.TypeReg:
			err = write(ctx, root, name, h.FileInfo().Mode().Perm()|0o600, t)
		case tar.TypeSymlink: // a library under its other names
			if err = root.MkdirAll(path.Dir(name), 0o700); err == nil {
				err = root.Symlink(h.Linkname, name)
			}
		}
		if err != nil {
			return err
		}
	}
}

func write(ctx context.Context, root *os.Root, name string, mode fs.FileMode, in io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
		return err
	}
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
