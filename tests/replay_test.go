//go:build attacktest

package tests

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/library"
	"github.com/bclml/yourbook/src/replay"
)

// far is a box far away, with one song or video.
type far struct {
	data []byte
	kind atomic.Value
	code atomic.Int32 // instead of an answer
	sent atomic.Int64
	late time.Duration
	mu   sync.Mutex
}

func (f *far) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	time.Sleep(f.late)
	if code := f.code.Load(); code != 0 {
		http.Error(w, "no", int(code))
		return
	}
	count := httptest.NewRecorder()
	count.Header().Set("Content-Type", f.kind.Load().(string))
	http.ServeContent(count, r, "", time.Time{}, bytes.NewReader(f.data))
	f.sent.Add(int64(count.Body.Len()))
	for k, v := range count.Header() {
		w.Header()[k] = v
	}
	w.WriteHeader(count.Code)
	w.Write(count.Body.Bytes())
}

func newFar(size int, kind string) *far {
	f := &far{data: make([]byte, size)}
	rand.NewChaCha8([32]byte{1}).Read(f.data)
	f.kind.Store(kind)
	return f
}

func TestReplay(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "replay")
	free := atomic.Int64{}
	free.Store(1 << 40)
	k := must(replay.Open(dir, func(string) int64 { return free.Load() }))
	defer k.Close()
	get := func(f *far, person, path, part string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(context.Background(), "GET", path, nil)
		if part != "" {
			r.Header.Set("Range", part)
		}
		w := httptest.NewRecorder()
		k.Serve(w, r, person, f)
		return w
	}
	song := newFar(5<<20+123, "audio/mpeg")
	size := int64(len(song.data))
	// The start of a song brings the rest, without being asked for it.
	if w := get(song, "ann", "/song", "bytes=0-99"); w.Code != 206 || !bytes.Equal(w.Body.Bytes(), song.data[:100]) || w.Header().Get("Content-Type") != "audio/mpeg" {
		t.Fatal(w.Code, w.Header())
	}
	until(t, "the whole song", func() bool { return song.sent.Load() >= size })
	if w := get(song, "ann", "/song", "bytes=0-"); w.Code != 206 || !bytes.Equal(w.Body.Bytes(), song.data) {
		t.Fatal("it isn't the same song", w.Code, w.Body.Len())
	}
	if w := get(song, "ann", "/song", "bytes=-50"); !bytes.Equal(w.Body.Bytes(), song.data[size-50:]) {
		t.Fatal("the end is wrong")
	}
	if got := song.sent.Load(); got != size {
		t.Errorf("fetched %d for a song of %d", got, size)
	}
	// Nobody can read it on the drive, and nobody else gets it from here.
	files := must(filepath.Glob(filepath.Join(dir, "*")))
	if len(files) != int((size+256<<10-1)/(256<<10)) {
		t.Error(len(files), "files")
	}
	for _, name := range files {
		if data := must(os.ReadFile(name)); bytes.Contains(song.data, data[20:60]) {
			t.Fatal("the song can be read on the drive")
		}
	}
	get(song, "ben", "/song", "bytes=0-9")
	if song.sent.Load() == size {
		t.Error("someone else got it without asking the box")
	}
	// A damaged or swapped part is fetched again.
	swapped := must(os.ReadFile(files[0]))
	for _, name := range files {
		if bytes.Equal(must(os.ReadFile(name)), swapped) {
			continue
		}
		check(t, os.WriteFile(name, swapped, 0o600))
	}
	if w := get(song, "ann", "/song", "bytes=0-"); !bytes.Equal(w.Body.Bytes(), song.data) {
		t.Fatal("a swapped part was played")
	}

	// The start of a video in a list of posts doesn't bring all of it.
	film := newFar(40<<20, "video/mp4")
	get(film, "ann", "/film", "bytes=0-99")
	time.Sleep(300 * time.Millisecond)
	if got := film.sent.Load(); got > 2<<20 {
		t.Errorf("only looking at it brought %d", got)
	}
	get(film, "ann", "/film", "bytes=0-5242880")
	until(t, "the video ahead", func() bool { return film.sent.Load() >= 36<<20 })

	// Pictures, downloads and refusals go through as they are.
	picture := newFar(1000, "image/jpeg")
	if w := get(picture, "ann", "/picture", ""); w.Code != 200 || w.Body.Len() != 1000 {
		t.Error(w.Code)
	}
	if w := get(picture, "ann", "/file", "bytes=0-9"); w.Code != 206 || w.Body.Len() != 10 {
		t.Error(w.Code)
	}
	no := newFar(1000, "video/mp4")
	no.code.Store(422)
	if w := get(no, "ann", "/no", "bytes=0-"); w.Code != 422 || strings.TrimSpace(w.Body.String()) != "no" {
		t.Error(w.Code, w.Body)
	}
	// A nearly full drive keeps little.
	free.Store(1 << 20)
	get(newFar(3<<20, "audio/mpeg"), "ann", "/other", "bytes=0-")
	left := int64(0)
	for _, name := range must(filepath.Glob(filepath.Join(dir, "*"))) {
		left += must(os.Stat(name)).Size()
	}
	if left > 12<<20 {
		t.Errorf("kept %d", left)
	}
	check(t, k.Close())
	if _, err := os.Stat(dir); err == nil {
		t.Error("it is still on the drive")
	}
}

// Someone may take back what they shared. Then it doesn't play from here.
func TestReplayAsksAgain(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "replay")
	k := must(replay.Open(dir, nil))
	defer k.Close()
	k.Again = 0
	song := newFar(300<<10, "audio/mpeg")
	get := func() int {
		r := httptest.NewRequestWithContext(context.Background(), "GET", "/song", nil)
		r.Header.Set("Range", "bytes=0-")
		w := httptest.NewRecorder()
		k.Serve(w, r, "ann", song)
		io.Copy(io.Discard, w.Body)
		return w.Code
	}
	if code := get(); code != 206 {
		t.Fatal(code)
	}
	song.code.Store(http.StatusBadGateway) // the phone is on a train
	if code := get(); code != 206 {
		t.Error("without a connection:", code)
	}
	song.code.Store(http.StatusUnprocessableEntity)
	if code := get(); code != 422 {
		t.Error("after it was taken back:", code)
	}
}

// A song from the box plays again on a phone that lost its connection.
func TestReplayOnALinkedPhone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	main := startComputer(t, in("main"), freePort(t))
	check(t, main.do("setup", map[string]string{"name": "Ana", "store": in("ana"), "password": "ana's password"}, nil))
	check(t, main.do("home-open", map[string]bool{"on": true}, nil))
	var code struct{ Code string }
	check(t, main.do("home-code", struct{}{}, &code))
	phone := startComputer(t, in("phone"), freePort(t))
	check(t, phone.do("link", map[string]string{"code": code.Code}, nil))
	p, _ := phone.look(t)
	check(t, phone.do("signin", map[string]string{"id": p.People[0].ID, "password": "ana's password"}, nil))

	song := newFar(3<<20, "").data
	write(t, dir, "music/song.mp3", string(song))
	check(t, phone.do("plan", box.BackupPlan{Folders: []string{in("music")}}, nil))
	check(t, phone.do("backup", struct{}{}, nil))
	var found library.Answer
	until(t, "the song", func() bool { phone.get(t, "library?limit=5", &found); return found.Total == 1 })
	play := func(part string) (int, []byte) {
		t.Helper()
		r := must(http.NewRequest("GET", phone.base+"/api/library/file?id="+found.Items[0].ID, nil))
		r.Header.Set("Range", part)
		res := must(phone.http.Do(r))
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, data
	}
	if code, data := play("bytes=0-99"); code != 206 || !bytes.Equal(data, song[:100]) {
		t.Fatal(code, len(data))
	}
	until(t, "the whole song on the phone", func() bool {
		return len(must(filepath.Glob(filepath.Join(in("phone"), "replay", "*")))) == 12
	})
	check(t, main.do("home-open", map[string]bool{"on": false}, nil))
	if code, data := play("bytes=0-"); code != 206 || !bytes.Equal(data, song) {
		t.Error("without the box:", code, len(data))
	}
	check(t, phone.do("unlink", struct{}{}, nil))
	if code, _ := play("bytes=0-"); code == 206 {
		t.Error("it still plays after leaving the box")
	}
}

// Song titles show soon after the songs arrive.
func TestSongTitlesComeSoon(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := startComputer(t, filepath.Join(dir, "main"), freePort(t))
	check(t, c.do("setup", map[string]string{"name": "Ana", "store": filepath.Join(dir, "ana"), "password": "ana's password"}, nil))
	var found library.Answer
	c.get(t, "library?limit=5", &found)
	time.Sleep(time.Second) // the first look is over, and the next one is minutes away
	write(t, dir, "music/01.mp3", "ID3\x04\x00\x00\x00\x00\x00\x12TIT2\x00\x00\x00\x08\x00\x00\x03Harvest"+strings.Repeat("\xff", 500))
	check(t, c.do("import", map[string][]string{"paths": {filepath.Join(dir, "music")}}, nil))
	until(t, "the title", func() bool {
		c.get(t, "library?limit=5", &found)
		return found.Total == 1 && found.Items[0].Song != nil && found.Items[0].Song.Title == "Harvest"
	})
}
