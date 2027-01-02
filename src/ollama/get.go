package ollama

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bclml/yourbook/src/program"
)

const unfinished = ".new"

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
	if err := program.Fetch(ctx, program.File{Title: "Ollama", URL: from + f.name, Size: f.size, Sum: f.sum}, archive, progress); err != nil {
		return err
	}
	fresh := e.at(Version) + unfinished
	if err := errors.Join(os.RemoveAll(fresh), os.Mkdir(fresh, 0o700)); err != nil {
		return err
	}
	if err := program.Unpack(ctx, archive, fresh, func(name string) bool { return wanted(name, nvidia) }); err != nil {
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

// wanted leaves out what only NVIDIA graphics cards need.
func wanted(name string, nvidia bool) bool {
	return nvidia || !strings.Contains(strings.ToLower(name), "cuda")
}
