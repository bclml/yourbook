package same

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bclml/yourbook/src/backup"
	"github.com/bclml/yourbook/src/store"
)

const (
	// marker shows that the folder is really there. Without it, a drive that
	// isn't plugged in would look like everything was deleted.
	marker = ".ownbook-folder"
	half   = ".ownbook-part-" // a download that isn't complete
	many   = 20               // deleting more than this, and most of it, needs a yes

	// Deleting a large folder takes a while. What is seen halfway would look
	// like a few files, so it waits until nothing more disappears, and counts
	// together what was deleted within an hour.
	steady    = 500 * time.Millisecond
	mostLooks = 240
	lately    = time.Hour

	maxNotes = 50
)

// Host is the person's box, here or elsewhere at home.
type Host interface {
	backup.Pieces
	News(ctx context.Context, epoch string, since int64) (News, error)
	PutChanges(ctx context.Context, changes []Change) (Done, error)
	Get(ctx context.Context, id backup.PieceID) ([]byte, error)
}

// known is a file as this computer and the box last agreed on it.
type known struct {
	Rev      int64            `json:"rev"`
	Size     int64            `json:"size"`
	Modified time.Time        `json:"modified"`
	Pieces   []backup.PieceID `json:"pieces"`
}

// notes are what a computer remembers about its folder.
type notes struct {
	Folder string           `json:"folder"`
	Epoch  string           `json:"epoch"`
	Rev    int64            `json:"rev"`
	Files  map[string]known `json:"files"`

	// How many files were deleted here lately, and since when that counts.
	Lately int       `json:"lately,omitempty"`
	Since  time.Time `json:"since,omitzero"`
}

// ErrMany means that a lot was deleted here, which may be a mistake.
var ErrMany = errors.New("most of the folder was deleted on this computer")

type found struct {
	size     int64
	modified time.Time
}

type round struct {
	ctx      context.Context
	root     *os.Root
	host     Host
	n        *notes
	device   string
	here     map[string]found
	unsure   bool // part of the folder couldn't be read, so missing isn't deleted
	problems []string
}

// ours are names this package uses itself.
func ours(name string) bool { return name == marker || strings.HasPrefix(name, half) }

// skipped are files that programs make for a moment.
func skipped(name string) bool {
	switch strings.ToLower(name) {
	case "thumbs.db", "desktop.ini", ".ds_store":
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".part", ".crdownload", ".tmp":
		return true
	}
	return ours(name) || strings.HasPrefix(name, "~$") || strings.HasPrefix(name, ".~lock.")
}

// prepare makes a folder ready for its first round.
func prepare(folder string) error {
	if !filepath.IsAbs(folder) {
		return errors.New("choose a full path")
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, marker), []byte("YourBook keeps this folder the same on all your computers. Please leave this file here.\n"), 0o644)
}

// bring makes the folder and the box agree. Sure means that the person wants
// everything deleted that is missing here. The notes are good even if it fails
// halfway.
func bring(ctx context.Context, host Host, n *notes, device string, sure bool) ([]string, error) {
	root, err := os.OpenRoot(n.Folder)
	if err != nil {
		return nil, errors.New("the folder isn't there now")
	}
	defer root.Close()
	if _, err := root.Stat(marker); err != nil {
		return nil, errors.New("the folder isn't there now, or its file \"" + marker + "\" is gone")
	}
	if n.Files == nil {
		n.Files = map[string]known{}
	}
	r := &round{ctx: ctx, root: root, host: host, n: n, device: device, here: map[string]found{}}
	news, err := host.News(ctx, n.Epoch, n.Rev)
	if err != nil {
		return nil, err
	}
	theirs, listed := map[string]Entry{}, map[string]bool{}
	for _, e := range news.Entries {
		name := e.File.Path
		if !goodName(name) {
			return nil, errors.New("the box sent a list that can't be right")
		}
		listed[name] = true
		old, ok := n.Files[name]
		if !ok && e.Gone || ok && !e.Gone && old.Rev == e.Rev && slices.Equal(old.Pieces, e.File.Pieces) {
			continue // nothing new
		}
		theirs[name] = e
	}
	if news.All { // the box may know less than it did
		for name := range n.Files {
			if !listed[name] {
				delete(n.Files, name)
			}
		}
	}
	r.look(".")
	if r.ctx.Err() != nil {
		return nil, r.ctx.Err()
	}
	gone := r.missing()
	for range mostLooks {
		if gone == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(steady):
		}
		before := gone
		r.here, r.problems = map[string]found{}, nil
		r.look(".")
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if gone = r.missing(); gone == before {
			break
		}
	}
	if sure || time.Since(n.Since) > lately {
		n.Lately, n.Since = 0, time.Now().UTC()
	}
	if all := gone + n.Lately; gone > 0 && all > many && all > (len(n.Files)+n.Lately)/2 && !sure {
		return nil, ErrMany
	}

	failed := r.take(theirs)
	if err := r.send(theirs); err != nil {
		return r.problems, err
	}
	if !sure {
		n.Lately += gone
	}
	// What failed has to be in the news again the next time.
	if n.Epoch, n.Rev = news.Epoch, news.Rev; failed {
		n.Epoch = ""
	}
	return r.problems, ctx.Err()
}

// missing counts the files that were deleted here.
func (r *round) missing() (gone int) {
	for name := range r.n.Files {
		if _, ok := r.here[name]; !ok && !r.unsure {
			gone++
		}
	}
	return gone
}

func (r *round) note(name string, err error) {
	if len(r.problems) < maxNotes {
		r.problems = append(r.problems, name+": "+err.Error())
	}
}

// look lists the folder. Links are left alone: they could lead anywhere.
func (r *round) look(dir string) {
	list, err := fs.ReadDir(r.root.FS(), dir)
	if err != nil {
		r.unsure = true
		r.note(dir, err)
		return
	}
	for _, d := range list {
		if r.ctx.Err() != nil {
			return
		}
		name := path.Join(dir, d.Name())
		switch {
		case d.IsDir():
			r.look(name)
		case d.Type().IsRegular() && strings.HasPrefix(d.Name(), half):
			_ = r.root.Remove(filepath.FromSlash(name)) // left by a power cut; the next round tries again
		case d.Type().IsRegular() && !skipped(d.Name()) && goodName(name):
			info, err := d.Info()
			if err != nil {
				r.unsure = true
				continue
			}
			r.here[name] = found{info.Size(), info.ModTime()}
		}
	}
}

func (f found) like(k known) bool { return f.size == k.Size && f.modified.Equal(k.Modified) }

// take brings what other computers changed here.
func (r *round) take(theirs map[string]Entry) (failed bool) {
	for name, e := range theirs {
		if r.ctx.Err() != nil {
			return true
		}
		if err := r.takeOne(name, e); err != nil {
			r.note(name, err)
			failed = true
		}
	}
	return failed
}

func (r *round) takeOne(name string, e Entry) error {
	local, exists := r.here[name]
	old, had := r.n.Files[name]
	if exists && !(had && local.like(old)) { // changed here too, or only touched
		f, err := r.read(name, local)
		if err != nil {
			return err
		}
		switch {
		case !e.Gone && slices.Equal(f.Pieces, e.File.Pieces):
			r.agree(name, e, local)
			return nil
		case had && slices.Equal(f.Pieces, old.Pieces): // only touched
		case e.Gone:
			delete(r.n.Files, name) // a change is worth more than a deletion
			return nil
		default:
			if err := r.keepBoth(name); err != nil {
				return err
			}
			exists = false
		}
	}
	if e.Gone {
		if exists {
			if err := r.still(name, local); err != nil {
				return err
			}
			local, err := filepath.Localize(name)
			if err == nil {
				err = r.root.Remove(local)
			}
			if err != nil {
				return err
			}
			r.tidy(path.Dir(name))
		}
		delete(r.here, name)
		delete(r.n.Files, name)
		return nil
	}
	return r.fetch(name, e, local, exists)
}

// still checks that a file wasn't changed since it was looked at.
func (r *round) still(name string, was found) error {
	info, err := r.root.Stat(name)
	if err != nil {
		return err
	}
	if info.Size() != was.size || !info.ModTime().Equal(was.modified) {
		return errors.New("it is being changed right now")
	}
	return nil
}

func (r *round) fetch(name string, e Entry, was found, exists bool) error {
	local, err := filepath.Localize(name)
	if err != nil {
		return errors.New("this computer doesn't allow such a name")
	}
	if dir := filepath.Dir(local); dir != "." {
		if err := r.root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	part := filepath.Join(filepath.Dir(local), half+rand.Text()[:10])
	out, err := r.root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	var total int64
	for _, id := range e.File.Pieces {
		var data []byte
		if data, err = r.host.Get(r.ctx, id); err != nil {
			break
		}
		if _, err = out.Write(data); err != nil {
			break
		}
		total += int64(len(data))
	}
	if err == nil && total != e.File.Size {
		err = errors.New("the box sent something else")
	}
	err = errors.Join(err, out.Sync(), out.Close())
	if err == nil {
		err = r.root.Chtimes(part, e.File.Modified, e.File.Modified)
	}
	if err == nil && exists {
		err = r.still(name, was)
	} else if err == nil {
		if _, statErr := r.root.Lstat(local); statErr == nil {
			err = errors.New("a file with this name appeared just now")
		}
	}
	if err == nil {
		err = store.Again(func() error { return r.root.Rename(part, local) })
	}
	if err != nil {
		return errors.Join(err, store.Again(func() error { return r.root.Remove(part) }))
	}
	info, err := r.root.Stat(local)
	if err != nil {
		return err
	}
	r.agree(name, e, found{info.Size(), info.ModTime()})
	return nil
}

func (r *round) agree(name string, e Entry, f found) {
	r.here[name] = f
	r.n.Files[name] = known{Rev: e.Rev, Size: f.size, Modified: f.modified, Pieces: e.File.Pieces}
}

// keepBoth gives the version from here another name. It goes to the other
// computers as a new file.
func (r *round) keepBoth(name string) error {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" || strings.HasSuffix(stem, "/") { // such as ".bashrc"
		stem, ext = name, ""
	}
	clean := strings.Map(func(c rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, c) || c < ' ' {
			return '-'
		}
		return c
	}, r.device)
	for i := 1; i < 100; i++ {
		other := fmt.Sprintf("%s (from %s, %s)%s", stem, clean, time.Now().Format("2006-01-02"), ext)
		if i > 1 {
			other = fmt.Sprintf("%s (from %s, %s, %d)%s", stem, clean, time.Now().Format("2006-01-02"), i, ext)
		}
		if _, err := r.root.Lstat(filepath.FromSlash(other)); err == nil {
			continue
		}
		if err := r.root.Rename(filepath.FromSlash(name), filepath.FromSlash(other)); err != nil {
			return err
		}
		r.here[other] = r.here[name]
		delete(r.here, name)
		r.note(name, errors.New("it was changed on two computers, so both are kept: "+path.Base(other)))
		return nil
	}
	return errors.New("too many copies with this name")
}

// tidy removes folders that became empty.
func (r *round) tidy(dir string) {
	for dir != "." && r.root.Remove(filepath.FromSlash(dir)) == nil {
		dir = path.Dir(dir)
	}
}

// read puts a file's content on the box and describes it.
func (r *round) read(name string, was found) (backup.File, error) {
	f := backup.File{Path: name, Size: was.size, Modified: was.modified.UTC()}
	in, err := r.root.Open(filepath.FromSlash(name))
	if err != nil {
		return f, err
	}
	_, err = backup.Fill(r.ctx, &f, in, r.host)
	err = errors.Join(err, in.Close())
	if err == nil {
		err = r.still(name, was)
	}
	return f, err
}

// send tells the box what changed here.
func (r *round) send(theirs map[string]Entry) error {
	batch := []Change{}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		done, err := r.host.PutChanges(r.ctx, batch)
		if err != nil {
			return err
		}
		for _, name := range done.Names {
			r.note(name, errors.New("another file has the same name apart from capitals, so this one stays only here"))
		}
		for _, e := range done.Entries {
			if e.Gone {
				delete(r.n.Files, e.File.Path)
			} else {
				r.agree(e.File.Path, e, r.here[e.File.Path])
			}
		}
		batch = batch[:0]
		return nil
	}
	for name, f := range r.here {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		old, had := r.n.Files[name]
		if had && f.like(old) {
			continue
		}
		if e, waiting := theirs[name]; waiting && !e.Gone {
			continue // the next round looks at it again
		}
		file, err := r.read(name, f)
		if err != nil {
			if backup.IsStoreError(err) {
				return err
			}
			r.note(name, err)
			continue
		}
		if had && slices.Equal(file.Pieces, old.Pieces) { // only touched
			old.Size, old.Modified = f.size, f.modified
			r.n.Files[name] = old
			continue
		}
		if batch = append(batch, Change{File: file, Base: old.Rev}); len(batch) == maxBatch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if !r.unsure {
		for name, old := range r.n.Files {
			if _, ok := r.here[name]; ok {
				continue
			}
			if _, waiting := theirs[name]; waiting {
				continue
			}
			if batch = append(batch, Change{File: backup.File{Path: name, Pieces: []backup.PieceID{}}, Base: old.Rev, Gone: true}); len(batch) == maxBatch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}
