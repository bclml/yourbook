//go:build attacktest

package tests

import (
	"bytes"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/backup"
	"github.com/bclml/yourbook/src/box"
	sync "github.com/bclml/yourbook/src/same"
)

// quickly repeats until two folders hold the same files.
func sameFolders(t *testing.T, a, b string, want map[string]string) {
	t.Helper()
	clean := func(dir string) map[string]string {
		out := tree(t, dir)
		delete(out, ".ownbook-folder")
		return out
	}
	equal := func(x map[string]string) bool {
		if len(x) != len(want) {
			return false
		}
		for k, v := range want {
			if x[k] != v {
				return false
			}
		}
		return true
	}
	end := time.Now().Add(90 * time.Second)
	for !equal(clean(a)) || !equal(clean(b)) {
		if time.Now().After(end) {
			t.Fatalf("still different:\n%v\n%v\nwant %v", clean(a), clean(b), want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A folder is the same on the box and a laptop, whoever changes it, and no
// version is lost.
func TestOneFolderOnAllComputers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	b, _ := newBox(t, "Ana")
	defer b.Close()
	check(t, b.SetPlan(box.BackupPlan{Store: in("store")}))
	start := func(name string) *sync.Keeper {
		check(t, os.MkdirAll(in("notes-"+name), 0o700))
		k := must(sync.Start(in("notes-"+name), name, func(string) (sync.Host, error) { return b.SameHost(name), nil }))
		t.Cleanup(k.Close)
		return k
	}
	pc, laptop := start("pc"), start("laptop")
	write(t, in("pc"), "letter.txt", "first")
	write(t, in("pc"), "deep/er/photo.jpg", "picture")
	write(t, in("laptop"), "other.txt", "from the laptop")
	check(t, pc.Set("ana", in("pc")))
	check(t, laptop.Set("ana", in("laptop")))
	both := func(want map[string]string) {
		t.Helper()
		pc.Wake()
		laptop.Wake()
		time.Sleep(300 * time.Millisecond)
		stop := make(chan struct{})
		defer close(stop)
		go func() { // a busy computer may need another round
			for {
				select {
				case <-stop:
					return
				case <-time.After(2 * time.Second):
					pc.Wake()
					laptop.Wake()
				}
			}
		}()
		sameFolders(t, in("pc"), in("laptop"), want)
	}
	settle := func() { // a round on each side with nothing to do
		for range 3 {
			pc.Wake()
			time.Sleep(250 * time.Millisecond)
			laptop.Wake()
			time.Sleep(250 * time.Millisecond)
		}
	}
	settle()
	both(map[string]string{"letter.txt": "first", "deep/er/photo.jpg": "picture", "other.txt": "from the laptop"})

	write(t, in("laptop"), "letter.txt", "second version")
	check(t, os.Remove(filepath.Join(in("pc"), "other.txt")))
	settle()
	both(map[string]string{"letter.txt": "second version", "deep/er/photo.jpg": "picture"})

	// Changed on both at once: both stay.
	write(t, in("pc"), "letter.txt", "the pc says so")
	write(t, in("laptop"), "letter.txt", "but the laptop disagrees")
	settle()
	settle()
	var got map[string]string
	bothStay := func() bool {
		got = tree(t, in("pc"))
		texts := ""
		for name, text := range got {
			if strings.HasPrefix(name, "letter") {
				texts += text + "|"
			}
		}
		return strings.Contains(texts, "the pc says so") && strings.Contains(texts, "but the laptop disagrees")
	}
	for range 20 { // a busy computer may need more rounds
		if bothStay() {
			break
		}
		settle()
	}
	if !bothStay() {
		t.Fatalf("lost a version: %v, and on the laptop %v", got, tree(t, in("laptop")))
	}
	delete(got, ".ownbook-folder")
	both(got)

	// A drive that isn't there, or a wiped folder, deletes nothing elsewhere.
	check(t, os.Rename(in("laptop"), in("unplugged")))
	laptop.Wake()
	until(t, "a word about the missing folder", func() bool { return laptop.Status("ana").Problem != "" })
	check(t, os.Rename(in("unplugged"), in("laptop")))
	both(got)
	for i := range 30 {
		write(t, in("pc"), "many/"+strings.Repeat("x", i+1)+".txt", "one of many")
		got["many/"+strings.Repeat("x", i+1)+".txt"] = "one of many"
	}
	settle()
	both(got)
	check(t, os.RemoveAll(filepath.Join(in("laptop"), "many")))
	laptop.Wake()
	until(t, "a question before deleting", func() bool { return laptop.Status("ana").Many })
	check(t, laptop.Answer("ana", false))
	settle()
	both(got)

	// The same when they disappear slowly, while it is looking.
	for i := range 30 {
		check(t, os.Remove(filepath.Join(in("laptop"), "many", strings.Repeat("x", i+1)+".txt")))
		laptop.Wake()
		time.Sleep(50 * time.Millisecond)
	}
	until(t, "a question before deleting slowly", func() bool { return laptop.Status("ana").Many })
	check(t, laptop.Answer("ana", false))
	settle()
	both(got)

	// And when there is a pause in between.
	for i := range 30 {
		if i == 15 {
			laptop.Wake()
			until(t, "the first half", func() bool { return len(tree(t, in("pc"))) == len(got)+1 }) // and the marker
		}
		name := "many/" + strings.Repeat("x", i+1) + ".txt"
		check(t, os.Remove(filepath.Join(in("laptop"), filepath.FromSlash(name))))
		if i < 15 {
			delete(got, name)
		}
	}
	laptop.Wake()
	until(t, "a question about the second half", func() bool { return laptop.Status("ana").Many })
	check(t, laptop.Answer("ana", false))
	settle()
	both(got)

	// Names that would lead out of the folder are refused.
	for _, name := range []string{"../evil", "/evil", "a/../../b", `a\b`, "", ".ownbook-folder"} {
		if _, err := b.SameBook().Put(t.Context(), "thief", []sync.Change{{File: backup.File{Path: name, Pieces: []backup.PieceID{}}}}); err == nil {
			t.Errorf("took %q", name)
		}
	}
	// So is a file whose content never arrived.
	if _, err := b.SameBook().Put(t.Context(), "thief", []sync.Change{{File: backup.File{Path: "x", Size: 3, Pieces: []backup.PieceID{backup.PieceID(strings.Repeat("ab", 32))}}}}); err == nil {
		t.Error("took a file without its content")
	}
}

// The same through a real connection between two computers, which may read only
// what is in the folder.
func TestFolderThroughTheDoor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	main, laptop, _ := linkedPair(t, dir)
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	write(t, a, "hello.txt", "from the box")
	check(t, main.do("same-set", map[string]string{"folder": a}, nil))
	var now struct {
		Folder, Problem string
		Files           int
	}
	until(t, "the first round", func() bool { check(t, main.do("same-now", struct{}{}, &now)); return now.Files == 1 })
	check(t, laptop.do("same-set", map[string]string{"folder": b}, nil))
	sameFolders(t, a, b, map[string]string{"hello.txt": "from the box"})
	write(t, b, "back.txt", "from the laptop")
	check(t, laptop.do("same-set", map[string]string{"folder": ""}, nil))
	check(t, laptop.do("same-set", map[string]string{"folder": b}, nil)) // starts a round
	until(t, "the laptop's file", func() bool {
		check(t, laptop.do("same-now", struct{}{}, &now))
		return now.Files == 2
	})
	check(t, main.do("same-set", map[string]string{"folder": a}, nil))
	sameFolders(t, a, b, map[string]string{"hello.txt": "from the box", "back.txt": "from the laptop"})
}

// An iPhone has only a browser. It gets in with a code, once, and out again.
func TestBrowserAtHome(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	door := freePort(t)
	freePort(t) // the one next to it
	main := startComputer(t, filepath.Join(dir, "main"), door)
	check(t, main.do("setup", map[string]string{"name": "Ana", "store": filepath.Join(dir, "ana"), "password": "ana's password"}, nil))
	if main.do("home-browsers", map[string]bool{"on": true}, nil) == nil {
		t.Fatal("open although the door is shut")
	}
	check(t, main.do("home-open", map[string]bool{"on": true}, nil))
	check(t, main.do("home-browsers", map[string]bool{"on": true}, nil))
	var link struct{ Code string }
	check(t, main.do("home-browser", struct{}{}, &link))
	at := must(url.Parse(link.Code))
	token := at.Fragment
	phone := func() *http.Client {
		return &http.Client{Jar: must(cookiejar.New(nil)), Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	}
	base := "https://" + at.Host
	get := func(c *http.Client, path string) (int, string) {
		t.Helper()
		res := must(c.Get(base + path))
		defer res.Body.Close()
		return res.StatusCode, string(must(io.ReadAll(res.Body)))
	}
	post := func(c *http.Client, path, body string) (int, string) {
		t.Helper()
		res := must(c.Post(base+path, "application/json", strings.NewReader(body)))
		defer res.Body.Close()
		return res.StatusCode, string(must(io.ReadAll(res.Body)))
	}
	mine, thief := phone(), phone()
	if code, page := get(mine, "/let-me-in"); code != 200 || !strings.Contains(page, "Use your box") {
		t.Fatal(code, page)
	}
	for _, path := range []string{"/", "/api/page", "/app.js"} {
		if code, _ := get(thief, path); code != http.StatusForbidden {
			t.Errorf("%s is open to anyone: %d", path, code)
		}
	}
	if code, text := post(mine, "/let-me-in", `{"token":"`+token+`","name":"iPhone"}`); code != http.StatusNoContent {
		t.Fatal(code, text)
	}
	if code, _ := post(thief, "/let-me-in", `{"token":"`+token+`","name":"thief"}`); code != http.StatusForbidden {
		t.Error("the code worked twice")
	}
	if code, page := get(mine, "/"); code != 200 || !strings.Contains(page, "app.js") {
		t.Fatal(code)
	}
	p, _ := main.look(t)
	if code, text := post(mine, "/api/signin", `{"id":"`+p.People[0].ID+`","password":"ana's password"}`); code != 200 {
		t.Fatal(code, text)
	}
	if code, text := get(mine, "/api/page"); code != 200 || !strings.Contains(text, `"browser":true`) || !strings.Contains(text, `"ready":true`) {
		t.Fatal(code, text)
	}
	if code, _ := post(mine, "/api/restore", `{}`); code != http.StatusForbidden {
		t.Error("a browser can restore onto the box's computer")
	}
	res := must(mine.Post(base+"/api/library/add?name=note.txt", "", bytes.NewReader([]byte("from my phone"))))
	if res.Body.Close(); res.StatusCode != 200 {
		t.Error("could not add a file")
	}
	// A website that gives this address its own name gets nothing.
	req := must(http.NewRequest("GET", base+"/", nil))
	req.Host = "evil.example"
	if res := must(mine.Do(req)); res.StatusCode != http.StatusForbidden {
		t.Error("answered to another name")
	}
	p, _ = main.look(t)
	check(t, main.do("home-remove", map[string]string{"id": p.Home.Devices[0].ID}, nil))
	if code, _ := get(mine, "/api/page"); code != http.StatusForbidden {
		t.Error("still inside after being removed")
	}
}
