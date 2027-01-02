package same

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/bclml/yourbook/src/backup"
	"github.com/bclml/yourbook/src/store"
)

const (
	every     = 30 * time.Second
	notesFile = "same-folder-" // and the person
)

// Status is what the person sees.
type Status struct {
	Folder   string    `json:"folder"`
	Busy     bool      `json:"busy,omitempty"`
	Last     time.Time `json:"last,omitzero"` // the last time all was the same
	Files    int       `json:"files"`
	Problem  string    `json:"problem,omitempty"`
	Problems []string  `json:"problems,omitempty"` // single files
	Many     bool      `json:"many,omitempty"`     // needs a yes before deleting
}

// Keeper looks after the folders of everyone who uses this computer.
type Keeper struct {
	dir, device string
	host        func(person string) (Host, error)
	stop        context.CancelFunc
	tasks       sync.WaitGroup
	wake        chan struct{}

	one  sync.Mutex // a round, or a change of the folder
	mu   sync.Mutex
	all  map[string]*notes
	now  map[string]Status
	sure map[string]bool
}

// Start loads the notes in dir. Host gives a person's box, or says why it
// can't be used now.
func Start(dir, device string, host func(person string) (Host, error)) (*Keeper, error) {
	k := &Keeper{dir: dir, device: device, host: host, wake: make(chan struct{}, 1), all: map[string]*notes{}, now: map[string]Status{}, sure: map[string]bool{}}
	files, err := filepath.Glob(filepath.Join(dir, notesFile+"*.json"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		n := &notes{}
		data, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(data, n)
		}
		if err != nil { // the folder has to be chosen again; nothing in it is lost
			slog.Warn("the notes about a shared folder can't be read", "file", file, "error", err)
			continue
		}
		base := filepath.Base(file)
		k.all[base[len(notesFile):len(base)-len(".json")]] = n
	}
	ctx, stop := context.WithCancel(context.Background())
	k.stop = stop
	k.tasks.Go(func() { k.loop(ctx) })
	return k, nil
}

// Close stops and waits.
func (k *Keeper) Close() {
	k.stop()
	k.tasks.Wait()
}

func (k *Keeper) loop(ctx context.Context) {
	for {
		k.mu.Lock()
		people := make([]string, 0, len(k.all))
		for person := range k.all {
			people = append(people, person)
		}
		k.mu.Unlock()
		for _, person := range people {
			k.round(ctx, person)
		}
		select {
		case <-ctx.Done():
			return
		case <-k.wake:
		case <-time.After(every):
		}
	}
}

func (k *Keeper) round(ctx context.Context, person string) {
	k.one.Lock()
	defer k.one.Unlock()
	k.mu.Lock()
	n, sure := k.all[person], k.sure[person]
	if n == nil {
		k.mu.Unlock()
		return
	}
	s := k.now[person]
	s.Busy = true
	k.now[person] = s
	k.mu.Unlock()
	host, err := k.host(person)
	var problems []string
	if err == nil {
		epoch, rev := n.Epoch, n.Rev
		problems, err = bring(ctx, host, n, k.device, sure)
		if err != nil {
			n.Epoch, n.Rev = epoch, rev
		}
		// What was done is noted even if something else failed.
		err = errors.Join(err, k.save(person, n))
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.all[person] != n {
		return
	}
	s.Busy, s.Files, s.Problem, s.Problems, s.Many = false, len(n.Files), "", problems, errors.Is(err, ErrMany)
	if err != nil {
		s.Problem = err.Error()
	} else {
		s.Last = time.Now().UTC()
		delete(k.sure, person)
	}
	k.now[person] = s
}

func (k *Keeper) file(person string) string {
	return filepath.Join(k.dir, notesFile+filepath.Base(person)+".json")
}

func (k *Keeper) save(person string, n *notes) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return store.Replace(k.file(person), data)
}

// Set chooses the folder on this computer, or stops with "". Files stay where
// they are.
func (k *Keeper) Set(person, folder string) error {
	k.one.Lock()
	defer k.one.Unlock()
	if folder == "" {
		if err := os.Remove(k.file(person)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		delete(k.all, person)
		delete(k.now, person)
		return nil
	}
	folder = filepath.Clean(folder)
	// A folder that holds YourBook's own files would copy them round and round.
	if within(folder, k.dir) || holdsBackup(folder) {
		return errors.New("YourBook keeps its own files there; choose another folder")
	}
	if err := prepare(folder); err != nil {
		return err
	}
	k.mu.Lock()
	for other, n := range k.all {
		if other != person && within(folder, n.Folder) {
			k.mu.Unlock()
			return errors.New("someone else's folder is there")
		}
	}
	k.mu.Unlock()
	n := &notes{Folder: folder, Files: map[string]known{}}
	if err := k.save(person, n); err != nil {
		return err
	}
	k.mu.Lock()
	k.all[person], k.now[person] = n, Status{}
	k.mu.Unlock()
	k.Wake()
	return nil
}

// holdsBackup looks for a backup in the folder, right below it, and around it.
func holdsBackup(folder string) bool {
	has := func(dir string) bool { return backup.IsStore(dir) }
	for dir := folder; ; dir = filepath.Dir(dir) {
		if has(dir) {
			return true
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	entries, _ := os.ReadDir(folder) // a new folder isn't there yet
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.IsDir() && has(filepath.Join(folder, e.Name())) })
}

func within(a, b string) bool {
	x, err := filepath.Rel(a, b)
	y, err2 := filepath.Rel(b, a)
	return err == nil && filepath.IsLocal(x) || err2 == nil && filepath.IsLocal(y)
}

// Answer says what to do after most of the folder was deleted here: delete it
// everywhere, or bring it back.
func (k *Keeper) Answer(person string, everywhere bool) error {
	k.one.Lock()
	defer k.one.Unlock()
	k.mu.Lock()
	n := k.all[person]
	if n == nil {
		k.mu.Unlock()
		return errors.New("there is no such folder on this computer")
	}
	k.sure[person] = everywhere
	k.mu.Unlock()
	if !everywhere {
		n.Files, n.Epoch, n.Rev, n.Lately = map[string]known{}, "", 0, 0
		if err := k.save(person, n); err != nil {
			return err
		}
	}
	k.Wake()
	return nil
}

// People lists who has such a folder on this computer.
func (k *Keeper) People() (out []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for person := range k.all {
		out = append(out, person)
	}
	return out
}

// Wake starts a round now.
func (k *Keeper) Wake() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// Status describes a person's folder on this computer.
func (k *Keeper) Status(person string) Status {
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.now[person]
	if n := k.all[person]; n != nil {
		s.Folder = n.Folder
	}
	return s
}
