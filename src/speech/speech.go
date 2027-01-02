// Package speech turns what someone says into text, on the box itself. It uses
// the free whisper.cpp program, and a language model in one file. YourBook gets
// both with one press, see get.go. The program runs only for the moment it is needed, so it
// takes no memory otherwise. Recordings are deleted right after.
package speech

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bclml/yourbook/src/tools"
)

const (
	command  = "whisper-cli"
	maxSound = 5 << 20
	patience = 90 * time.Second
)

// Status tells what is there.
type Status struct {
	Program bool    `json:"program"`
	Model   string  `json:"model,omitempty"`
	Can     bool    `json:"can"` // YourBook can get the program itself
	MB      int64   `json:"mb"`  // to download
	Busy    bool    `json:"busy"`
	Part    float64 `json:"part"`
	Problem string  `json:"problem,omitempty"`
	Site    string  `json:"site"`
}

// Ear is the box's speech recognition.
type Ear struct {
	dir string
	one sync.Mutex // one at a time, because each takes all the computer has

	mu  sync.Mutex
	now Status
}

// New looks for models in dir.
func New(dir string) *Ear { return &Ear{dir: dir} }

func (e *Ear) model() string {
	found, _ := filepath.Glob(filepath.Join(e.dir, "ggml-*.bin"))
	best, size := "", int64(0)
	for _, f := range found {
		if info, err := os.Stat(f); err == nil && info.Size() > size {
			best, size = f, info.Size()
		}
	}
	return best
}

// Status describes it.
func (e *Ear) Status() Status {
	e.mu.Lock()
	s := e.now
	e.mu.Unlock()
	_, s.Can = files[runtime.GOOS+"/"+runtime.GOARCH]
	s.Program = e.program() != ""
	s.MB = total(e.missing(0)) / 1e6
	if m := e.model(); m != "" {
		s.Model = filepath.Base(m)
	}
	for _, t := range tools.List() {
		if t.Name == command {
			s.Site = t.Site
		}
	}
	return s
}

// What the program writes for sounds that aren't words.
var noises = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|♪`)

// Ready reports whether it can.
func (e *Ear) Ready() bool { return e.program() != "" && e.model() != "" }

// Hear turns a short recording into text. It must be a WAV file with one
// channel of 16000 samples a second; the page makes it so.
func (e *Ear) Hear(ctx context.Context, wav []byte) (string, error) {
	if len(wav) < 44 || len(wav) > maxSound || !bytes.HasPrefix(wav, []byte("RIFF")) || string(wav[8:12]) != "WAVE" {
		return "", errors.New("that is not a short recording")
	}
	run, model := e.program(), e.model()
	if run == "" || model == "" {
		return "", errors.New("your box can't understand speech yet. See Hardware for what it needs")
	}
	e.one.Lock()
	defer e.one.Unlock()
	f, err := os.CreateTemp("", "yourbook-*.wav")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(wav)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	out, err := tools.Quiet(ctx, run, "-m", model, "-f", f.Name(), "-l", "auto", "-nt", "-np", "-t", fmt.Sprint(max(1, min(8, runtime.NumCPU()-1)))).Output()
	if err != nil {
		return "", errors.New("the speech program didn't work")
	}
	return strings.Join(strings.Fields(noises.ReplaceAllString(string(out), " ")), " "), nil
}
