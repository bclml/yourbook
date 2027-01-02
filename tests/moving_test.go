//go:build attacktest

package tests

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bclml/yourbook/src/backup"
	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/home"
	"github.com/bclml/yourbook/src/house"
	"github.com/bclml/yourbook/src/places"
)

func startHouse(t *testing.T, dir string) *house.House {
	t.Helper()
	h := must(house.Open(dir, box.Options{Listen: "127.0.0.1:0"}))
	t.Cleanup(func() { h.Close() })
	return h
}

// restored restores the newest backup and returns what one file says.
func restored(t *testing.T, b *box.Box, name string) string {
	t.Helper()
	versions := must(b.Versions())
	if len(versions) == 0 {
		t.Fatal("there is no backup")
	}
	into := t.TempDir()
	if _, problems, err := b.Restore(t.Context(), versions[0].ID, "", into); err != nil || len(problems) > 0 {
		t.Fatal(err, problems)
	}
	var text string
	check(t, filepath.WalkDir(into, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == name {
			text = string(must(os.ReadFile(p)))
		}
		return err
	}))
	return text
}

// Choosing a folder gives everyone a folder with their name in it, and brings
// the backups there, also of someone who signs in later.
func TestBackupsMoveToOneFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	h := startHouse(t, in("home"))
	write(t, dir, "photos/beach.jpg", "the beach")
	ana, err := h.Add("Ana", in("old ana"), "ana's password", "")
	check(t, err)
	check(t, h.SignIn(ana, "ana's password"))
	b := must(h.Box(ana))
	check(t, b.SetPlan(box.BackupPlan{Store: in("old ana"), Folders: []string{in("photos")}}))
	check(t, b.BackUp(t.Context()))
	join := must(h.JoinCode(ana, false))
	ben, err := h.Add("Ben", in("old ben"), "ben's password", join)
	check(t, err)
	check(t, h.SignIn(ben, "ben's password"))
	check(t, must(h.Box(ben)).SetPlan(box.BackupPlan{Store: in("old ben"), Folders: []string{in("photos")}}))
	check(t, must(h.Box(ben)).BackUp(t.Context()))

	if h.SetFolder(ben, in("Backups")) == nil {
		t.Fatal("anyone could move everyone's backups")
	}
	if h.SetFolder(ana, in("old ana")) == nil || h.SetFolder(ana, in("photos")) == nil {
		t.Fatal("a backup went inside itself, or inside what it backs up")
	}
	if b.Status().Moving != nil || h.Folder() != "" {
		t.Fatal("a refused folder was remembered")
	}

	// Ben is asleep when the folder is chosen.
	check(t, h.Close())
	h = startHouse(t, in("home"))
	check(t, h.SignIn(ana, "ana's password"))
	b = must(h.Box(ana))
	check(t, h.SetFolder(ana, in("Backups")))
	until(t, "Ana's backup to move", func() bool { return b.Status().Plan.Store == in("Backups/Ana") })
	if _, err := os.Stat(in("old ana")); !os.IsNotExist(err) {
		left, _ := filepath.Glob(in("old ana/*")) // happened once, on a Mac
		t.Fatal("the old folder stayed", err, left)
	}
	if got := restored(t, b, "beach.jpg"); got != "the beach" {
		t.Fatalf("got %q", got)
	}
	if !backup.Exists(in("old ben")) {
		t.Fatal("the backup of someone who was asleep moved without them")
	}
	check(t, h.SignIn(ben, "ben's password"))
	b = must(h.Box(ben))
	until(t, "Ben's backup to move", func() bool { return b.Status().Plan.Store == in("Backups/Ben") })
	if got := restored(t, b, "beach.jpg"); got != "the beach" {
		t.Fatalf("got %q", got)
	}
	// The same folder again changes nothing, and what the page still
	// remembers can't bring back the old place.
	check(t, h.SetFolder(ana, in("Backups")))
	check(t, b.SetPlan(box.BackupPlan{Folders: []string{in("photos")}, Hours: 5}))
	if p := b.Status().Plan; p.Store != in("Backups/Ben") || p.Hours != 5 {
		t.Fatalf("%+v", p)
	}
	if got := h.PlaceIn(h.Folder(), "Ana"); got != in("Backups/Ana 2") {
		t.Fatalf("a second Ana would get %s", got)
	}
}

// To another drive, everything is copied and checked before the old one goes.
// Files of others in the old folder are left alone.
func TestBackupMovesToAnotherDrive(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	write(t, dir, "photos/beach.jpg", "the beach")
	o := must(home.At(in("home")))
	check(t, o.Setup("Ana", in("old"), "a long password"))
	b := must(box.Start(o, box.Options{Listen: "127.0.0.1:0"}))
	t.Cleanup(func() { b.Close() })
	check(t, b.SetPlan(box.BackupPlan{Store: in("old"), Folders: []string{in("photos")}}))
	check(t, b.BackUp(t.Context()))
	write(t, dir, "old/mine.txt", "not YourBook's")
	// A phone sent this, and has not finished its backup yet.
	piece, _, err := b.PutPiece(t.Context(), []byte("half a film"))
	check(t, err)
	// A move that was interrupted while it copied goes on by copying.
	must(o.OpenOrCreate(in("new (moving)")))

	check(t, b.MoveBackup(in("new")))
	until(t, "the move", func() bool { s := b.Status(); return s.Plan.Store == in("new") && !backup.Exists(in("old")) && !s.Busy })
	if got := restored(t, b, "beach.jpg"); got != "the beach" {
		t.Fatalf("got %q", got)
	}
	if got, err := b.Piece(piece); err != nil || string(got) != "half a film" {
		t.Fatal("the unfinished backup lost a piece", err)
	}
	if got := string(must(os.ReadFile(in("old/mine.txt")))); got != "not YourBook's" {
		t.Fatal(got)
	}
	if left := must(os.ReadDir(in("old"))); len(left) != 1 {
		t.Fatalf("%d things stayed in the old folder", len(left))
	}
	if _, err := os.Stat(in("new (moving)")); !os.IsNotExist(err) {
		t.Fatal("the half copy stayed")
	}

	// It can't go where something else is.
	write(t, dir, "full/thing.txt", "x")
	if b.MoveBackup(in("full")) == nil || b.MoveBackup("new") == nil {
		t.Fatal("moved to a bad place")
	}
	if s := b.Status(); s.Moving != nil || s.Plan.Store != in("new") {
		t.Fatalf("%+v", s.Moving)
	}

}

// The suggested folder is never one that somebody uses for something else.
func TestSuggestedFolderIsFree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	if got := places.Everyones(dir); got != in("YourBook") {
		t.Fatal(got)
	}
	write(t, dir, "YourBook/src/main.go", "a project")
	if got := places.Everyones(dir); got != in("YourBook 2") {
		t.Fatal(got)
	}
	// With a backup in it, it is the right one.
	o := must(home.At(in("home")))
	check(t, o.Setup("Ana", filepath.Join(in("YourBook 2"), "Ana"), "a long password"))
	if got := places.Everyones(dir); got != in("YourBook 2") {
		t.Fatal(got)
	}
}

func TestChooseAFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, "b/x.txt", "x")
	write(t, dir, "A/x.txt", "x")
	write(t, dir, ".secret/x.txt", "x")
	look := must(places.In(dir))
	if len(look.Folders) != 2 || look.Folders[0].Name != "A" || look.Parent != filepath.Dir(dir) {
		t.Fatalf("%+v", look)
	}
	made := must(places.New(dir, "My backups"))
	if must(os.Stat(made)); filepath.Dir(made) != dir {
		t.Fatal(made)
	}
	for _, bad := range []string{"", "..", "a/b", `a\b`, "My backups", "c:x"} {
		if _, err := places.New(dir, bad); err == nil {
			t.Fatalf("made %q", bad)
		}
	}
	if _, err := places.In("b"); err == nil {
		t.Fatal("looked in a folder without a full path")
	}
}

// A small picture that is made just while the backup moves doesn't leave a
// folder at the old place.
func TestMovingLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old, now := filepath.Join(dir, "old"), filepath.Join(dir, "new")
	s := must(backup.Create(old, []byte("key")))
	make := func(move bool) func() ([]byte, error) {
		return func() ([]byte, error) {
			if move {
				check(t, os.Rename(old, now))
			}
			return []byte("small"), nil
		}
	}
	if data := must(s.Cached("small/a", make(false))); string(data) != "small" {
		t.Fatalf("%q", data)
	}
	never := func() ([]byte, error) { return nil, errors.New("made twice") }
	if data := must(s.Cached("small/a", never)); string(data) != "small" {
		t.Fatalf("%q", data)
	}
	if data := must(s.Cached("small/b", make(true))); string(data) != "small" {
		t.Fatalf("%q", data)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("the old folder is back", err)
	}
}
