//go:build attacktest

package tests

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/home"
	"github.com/bclml/yourbook/src/house"
	"github.com/bclml/yourbook/src/talk"
)

// openHouseAt starts a house again, at the address it had.
func openHouseAt(t *testing.T, root string, was *house.House) *house.House {
	t.Helper()
	h, err := house.Open(root, box.Options{Listen: fmt.Sprintf("127.0.0.1:%d", was.People()[0].Port), Every: 300e6})
	check(t, err)
	t.Cleanup(func() { h.Close() })
	return h
}

func openHouse(t *testing.T, root string) *house.House {
	t.Helper()
	// Everyone in the house takes the next port up, so reserve ten in one go.
	listen := tenPorts()
	h, err := house.Open(root, box.Options{Listen: listen, Every: 300e6})
	check(t, err)
	t.Cleanup(func() { h.Close() })
	return h
}

// A roommate joins, makes friends, then moves out with everything.
func TestRoommateMovesOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shared := openHouse(t, filepath.Join(dir, "shared"))
	in := func(name string) string { return filepath.Join(dir, name) }

	runner, err := shared.Add("Ana", in("ana-store"), "ana's password", "")
	check(t, err)
	if _, err := shared.Add("Ben", in("ben-store"), "ben's password", "guess"); err == nil {
		t.Fatal("joined without a code")
	}
	join := must(shared.JoinCode(runner, false))
	ben, err := shared.Add("Ben", in("ben-store"), "ben's password", join)
	check(t, err)
	if _, err := shared.Add("Eve", in("eve-store"), "eve's password", join); err == nil {
		t.Fatal("a join code worked twice")
	}
	if _, err := shared.JoinCode(ben, false); err == nil {
		t.Fatal("only the runner may let people in")
	}

	// Sections sleep until their owner signs in, and only the owner can.
	if _, err := shared.Box(ben); !errors.Is(err, home.ErrLocked) {
		t.Fatal(err)
	}
	if err := shared.SignIn(ben, "ana's password"); !errors.Is(err, home.ErrPassword) {
		t.Fatal(err)
	}
	check(t, shared.SignIn(ben, "ben's password"))
	check(t, shared.SignIn(runner, "ana's password"))
	b, a := must(shared.Box(ben)), must(shared.Box(runner))
	if len(must(a.Friends())) != 0 || len(must(b.Friends())) != 0 {
		t.Fatal("people on one box are not friends by default")
	}

	carol, _ := newBox(t, "carol")
	defer carol.Close()
	swapCodes(t, b, carol)
	chat(t, b, carol, "a private message")
	write(t, dir, "photos/cat.jpg", "fur")
	check(t, b.SetPlan(box.BackupPlan{Store: in("ben-store"), Folders: []string{in("photos")}}))
	check(t, b.BackUp(t.Context()))

	// Nothing on disk gives the message or Carol's name away.
	check(t, filepath.WalkDir(in("shared"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if data := must(os.ReadFile(path)); bytes.Contains(data, []byte("private message")) || bytes.Contains(data, []byte("carol")) {
			t.Errorf("%s can be read without a password", path)
		}
		return nil
	}))

	check(t, shared.MoveOut(t.Context(), ben, "ben's password", in("usb")))
	if err := shared.SignIn(ben, "ben's password"); !errors.Is(err, house.ErrMoved) {
		t.Fatal("still running in the old place:", err)
	}

	// His own computer. Only his password opens the drive.
	own := openHouse(t, in("own"))
	if _, err := own.Import(in("usb"), "ana's password", "", ""); !errors.Is(err, home.ErrPassword) {
		t.Fatal("someone else's password:", err)
	}
	moved, err := own.Import(in("usb"), "ben's password", "", "")
	check(t, err)
	check(t, own.SignIn(moved, "ben's password"))
	b = must(own.Box(moved))
	if !slices.ContainsFunc(b.Talk().Messages(talk.Chat), func(m talk.Message) bool { return m.Body == "a private message" }) {
		t.Fatal("messages were left behind")
	}
	check(t, b.SetPlan(box.BackupPlan{Store: in("usb")}))
	_, _, err = b.Restore(t.Context(), must(b.Versions())[0].ID, "", in("back"))
	check(t, err)
	same(t, tree(t, in("back")), map[string]string{"cat.jpg": "fur"})
	chat(t, b, carol, "same me, new box")
	chat(t, carol, b, "nobody had to add anybody again")

	check(t, shared.Delete(ben, "ben's password"))
	if len(shared.People()) != 1 {
		t.Fatal(shared.People())
	}
	if _, err := os.Stat(in("ben-store")); err != nil {
		t.Fatal("deleting a section must leave backups alone:", err)
	}
}

func TestFailedMoveChangesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h := openHouse(t, filepath.Join(dir, "home"))
	id, err := h.Add("Ana", filepath.Join(dir, "store"), "ana's password", "")
	check(t, err)
	check(t, h.SignIn(id, "ana's password"))
	check(t, must(h.Box(id)).SetPlan(box.BackupPlan{Store: filepath.Join(dir, "store")}))
	write(t, dir, "full/file", "someone else's")
	if h.MoveOut(t.Context(), id, "ana's password", filepath.Join(dir, "full")) == nil {
		t.Fatal("moved into a folder that was in use")
	}
	must(h.Box(id)) // still running

	// A new password opens the backup as well, and the old one doesn't any more.
	if h.ChangePassword(id, "a wrong guess", "taken over!") == nil {
		t.Fatal("changed without the old password")
	}
	check(t, h.ChangePassword(id, "ana's password", "a fresh start"))
	check(t, h.SignIn(id, "a fresh start"))
	other := openHouse(t, filepath.Join(dir, "other"))
	if _, err := other.Import(filepath.Join(dir, "store"), "ana's password", "", ""); !errors.Is(err, home.ErrPassword) {
		t.Fatal("the old password still opens the backup:", err)
	}
	must(other.Import(filepath.Join(dir, "store"), "a fresh start", "", ""))
	for range 5 {
		h.SignIn(id, "a wrong guess")
	}
	if h.SignIn(id, "a fresh start") == nil {
		t.Fatal("guessing is not slowed down")
	}
}

// Boxes made before passwords existed keep their friends and messages.
func TestOlderBoxGetsAPassword(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := must(home.At(filepath.Join(dir, "home")))
	check(t, old.Setup("Ana", filepath.Join(dir, "store"), "a long password"))
	b := startBox(t, old, freePort(t))
	must(b.Talk().Publish("an old post", nil, nil))
	check(t, b.Close())
	check(t, os.WriteFile(old.Path(home.SettingsFile), []byte(`{"backup":{"store":"x","hours":6}}`), 0o600))

	h := openHouse(t, filepath.Join(dir, "home"))
	id := h.People()[0].ID
	if h.SignIn(id, "ana's password") == nil {
		t.Fatal("signed in before choosing a password")
	}
	check(t, h.FirstPassword(id, "ana's password"))
	check(t, h.Close())
	h = openHouse(t, filepath.Join(dir, "home")) // it stays that way
	check(t, h.SignIn(id, "ana's password"))
	b = must(h.Box(id))
	if len(b.Talk().Feed()) != 1 || b.Status().Plan.Hours != 6 {
		t.Fatal("something was lost")
	}
	check(t, filepath.WalkDir(filepath.Join(dir, "home"), func(path string, d os.DirEntry, err error) error {
		if d != nil && d.Name() == "identity.key" {
			t.Error("the unlocked identity is still at", path)
		}
		return err
	}))
}
