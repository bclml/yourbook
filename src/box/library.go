package box

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/bclml/yourbook/src/archive"
	"github.com/bclml/yourbook/src/backup"
	"github.com/bclml/yourbook/src/library"
	"github.com/bclml/yourbook/src/media"
	"github.com/bclml/yourbook/src/online"
	"github.com/bclml/yourbook/src/talk"
)

// shelf remembers the library until there is a new backup.
type shelf struct {
	mu      sync.Mutex
	dir     string
	sources map[string]source // by snapshot, which never changes
	built   string
	library *library.Library
	known   map[string]library.Fact // see learn.go
	version int                     // changes with known
	shown   string                  // which backups and servers are in it
}

type source struct{ device, folder, site string }

// Library is everything in this person's newest backups and imports, and on
// the servers they chose to show.
func (b *Box) Library() (*library.Library, error) {
	store, err := b.mainStore()
	if err != nil {
		return nil, err
	}
	b.shelf.mu.Lock()
	defer b.shelf.mu.Unlock()
	linked, key := b.shownServers()
	before := b.shelf.shown
	l, err := b.shelf.open(store, linked, key)
	if b.shelf.shown != before {
		// Something is new, so song titles and the like are read soon, and not
		// at the next round in some minutes.
		select {
		case b.team.fresh <- struct{}{}:
		default: // it is about to anyway
		}
	}
	return l, err
}

func (s *shelf) open(store *backup.Store, linked []library.Server, linkedKey string) (*library.Library, error) {
	if s.dir != store.Dir() {
		s.dir, s.sources, s.library = store.Dir(), map[string]source{}, nil
	}
	ids, err := store.IDs()
	if err != nil {
		return nil, err
	}
	newest := map[source]string{}
	for _, id := range ids { // oldest first
		src, known := s.sources[id]
		if !known {
			snap, err := store.Head(id)
			if err != nil {
				continue // the backup check reports it; the rest still shows
			}
			src = source{snap.Device, snap.Source, ""}
			if snap.Import != "" && strings.HasPrefix(snap.Source, online.SourcePrefix) {
				src = source{"", snap.Source, snap.Import}
			} else if snap.Import != "" {
				src = source{"", id, snap.Import} // imports add up
			}
			s.sources[id] = src
		}
		newest[src] = id
	}
	wanted := []string{}
	for _, id := range ids {
		if src, ok := s.sources[id]; ok && newest[src] == id {
			wanted = append(wanted, id)
		}
	}
	shown := strings.Join(wanted, " ") + "\n" + linkedKey
	key := shown + "\n" + strconv.Itoa(s.version)
	if s.library != nil && s.built == key {
		return s.library, nil
	}
	snaps := []backup.Snapshot{}
	have := map[source]bool{}
	for _, id := range slices.Backward(ids) {
		src, ok := s.sources[id]
		if !ok || have[src] {
			continue
		}
		snap, err := store.Snapshot(id)
		if err != nil {
			continue // then the one before it
		}
		have[src] = true
		snaps = append(snaps, snap)
	}
	slices.Reverse(snaps)
	s.library, s.built = library.Build(snaps, linked, s.known), key
	s.shown = shown
	return s.library, nil
}

func (b *Box) item(id string) (*library.Item, *backup.Store, error) {
	l, err := b.Library()
	if err != nil {
		return nil, nil, err
	}
	i, ok := l.Item(id)
	if !ok {
		return nil, nil, errors.New("this is not in your library")
	}
	store, err := b.mainStore()
	return i, store, err
}

// OpenItem reads something in the library. The caller closes it.
func (b *Box) OpenItem(id string) (*library.Item, io.ReadSeekCloser, error) {
	i, store, err := b.item(id)
	if err != nil {
		return nil, nil, err
	}
	in, err := b.open(i, store)
	return i, in, err
}

// SmallPicture returns a small version of a photo.
func (b *Box) SmallPicture(id string) ([]byte, error) {
	i, store, err := b.item(id)
	if err != nil {
		return nil, err
	}
	if i.Kind == media.Video { // see KeepFilmPicture
		return store.Cached("small/"+id, func() ([]byte, error) { return nil, media.ErrCannotDraw })
	}
	if i.Kind != media.Photo {
		return nil, media.ErrCannotDraw
	}
	return store.Cached("small/"+id, func() ([]byte, error) { return b.draw(i, store, media.Small) })
}

// KeepFilmPicture keeps a picture from a video. YourBook can't read video itself,
// but browsers can, so the first one that shows a video sends a picture of it
// (film.js). After that every device gets it from here.
func (b *Box) KeepFilmPicture(id string, in io.Reader) error {
	i, store, err := b.item(id)
	if err != nil {
		return err
	}
	if i.Kind != media.Video {
		return errors.New("that is not a video")
	}
	// Drawn again, so that only a real, small picture is kept.
	_, err = store.Cached("small/"+id, func() ([]byte, error) { return media.Small(in) })
	return err
}

func (b *Box) draw(i *library.Item, store *backup.Store, how func(io.Reader) ([]byte, error)) ([]byte, error) {
	in, err := b.open(i, store)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return how(in)
}

// forFriends opens a photo or video as friends may see it: without the place
// and other notes the camera left in it, and photos in a smaller size.
func (b *Box) forFriends(id string) (io.ReadSeekCloser, error) {
	i, store, err := b.item(id)
	if err != nil {
		return nil, err
	}
	switch i.Kind {
	case media.Photo:
		data, err := store.Cached("friends/"+id, func() ([]byte, error) { return b.draw(i, store, media.ForFriends) })
		return readCloser{bytes.NewReader(data), io.NopCloser(nil)}, err
	case media.Video:
		// The smaller copy has no notes from the camera either.
		if f, _ := b.smallerVideo(store, id); f != nil {
			return readCloser{store.Open(*f), io.NopCloser(nil)}, nil
		}
		in, err := b.open(i, store)
		if err != nil {
			return nil, err
		}
		movie, err := media.MovieForFriends(in, i.Size)
		if err != nil {
			in.Close()
			return nil, err
		}
		return readCloser{movie, in}, nil
	}
	return nil, errors.New("only photos and videos can be shared")
}

type readCloser struct {
	io.ReadSeeker
	io.Closer
}

// Publish posts to friends, with photos and videos from this person's library.
func (b *Box) Publish(body string, items []string) (talk.Post, error) {
	return b.publish(body, items, talk.OnlyLook, talk.Extra{})
}

func (b *Box) publish(body string, items []string, allow talk.Allow, more talk.Extra) (talk.Post, error) {
	if allow != talk.OnlyLook && b.isYoung() {
		return talk.Post{}, errYoung
	}
	kinds, err := b.kindsOf(items)
	if err != nil {
		return talk.Post{}, err
	}
	return b.talk.PublishAllowed(strings.TrimSpace(body), kinds, items, allow, more)
}

// SendMedia sends a chat message with photos and videos from the library.
func (b *Box) SendMedia(to []talk.PersonID, body string, items []string, allow talk.Allow) (talk.Message, error) {
	if allow != talk.OnlyLook && b.isYoung() {
		return talk.Message{}, errYoung
	}
	kinds, err := b.kindsOf(items)
	if err != nil {
		return talk.Message{}, err
	}
	return b.talk.SendAllowed(to, strings.TrimSpace(body), kinds, items, allow)
}

// justAsItIs opens something in the library for whoever gets it by mail.
func (b *Box) justAsItIs(id string) (io.ReadSeekCloser, error) {
	_, in, err := b.OpenItem(id)
	return in, err
}

// SendFiles sends a mail with files from the library. A young person's photos
// and videos never leave as files, because whoever gets a file can keep it.
func (b *Box) SendFiles(to []talk.PersonID, subject, body string, items []string) (talk.Message, error) {
	files := []talk.Attachment{}
	for _, id := range items {
		i, _, err := b.item(id)
		if err != nil {
			return talk.Message{}, err
		}
		if (i.Kind == media.Photo || i.Kind == media.Video) && b.isYoung() {
			return talk.Message{}, errYoung
		}
		files = append(files, talk.Attachment{Name: path.Base(strings.ReplaceAll(i.Name, `\`, "/")), Size: i.Size})
	}
	return b.talk.SendFiles(to, subject, strings.TrimSpace(body), files, items)
}

// kindsOf also makes sure that each can be shown to friends.
func (b *Box) kindsOf(items []string) ([]talk.Medium, error) {
	kinds := []talk.Medium{}
	for _, id := range items {
		i, _, err := b.item(id)
		if err == nil {
			var in io.ReadSeekCloser
			if in, err = b.forFriends(id); err == nil {
				in.Close()
			}
		}
		if err != nil {
			return nil, err
		}
		kinds = append(kinds, talk.Medium(i.Kind))
	}
	return kinds, nil
}

// Import brings in an archive from another site.
func (b *Box) Import(ctx context.Context, paths []string) (archive.Report, error) {
	var report archive.Report
	err := b.exclusive(func() error {
		store, err := b.mainStore()
		if err != nil {
			return err
		}
		snap, r, err := archive.Read(ctx, paths, store)
		report = r
		if err != nil {
			return err
		}
		_, err = store.Save(snap)
		return err
	})
	return report, err
}

// StartImport checks that an import can start, runs it with run, and keeps the
// outcome for the owner to see.
func (b *Box) StartImport(ctx context.Context, paths []string, run func(func())) error {
	if len(paths) == 0 {
		return errors.New("choose an archive first")
	}
	if b.Status().Busy {
		return errors.New("a backup or restore is already running")
	}
	run(func() {
		report, err := b.Import(ctx, paths)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.imported = &ImportResult{Report: report}
		if err != nil {
			b.imported.Error = err.Error()
		}
	})
	return nil
}

// ImportResult is how the last import went.
type ImportResult struct {
	archive.Report
	Error string `json:"error,omitempty"`
}
