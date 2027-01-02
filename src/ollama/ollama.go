// Package ollama gets and runs Ollama, the free program that language models
// run with, so that nobody has to install it. It comes straight from its makers
// and is only used if it is exactly the file that we know. It lives in a folder
// of its own, answers this computer only, and stops together with YourBook.
//
// Someone who has installed Ollama themself keeps using that one: this package
// never touches it.
package ollama

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Version is the one we know. For a newer one, change it here together with the
// sizes and sums below, which the release's page on GitHub lists:
// gh api repos/ollama/ollama/releases/tags/vX -q '.assets[]|"\(.name) \(.size) \(.digest)"'
// The workflow "model" then tries it on real computers.
const Version = "0.40.26"

const startTime = time.Minute // an old drive takes long the first time

type file struct {
	name string
	size int64
	sum  string // SHA-256
}

var (
	from  = "https://github.com/ollama/ollama/releases/download/v" + Version + "/"
	files = map[string]file{
		"windows/amd64": {"ollama-windows-amd64.zip", 1812044673, "29af00634c3e9122d0c48bc4973b96b5a1fd62ce359b0a25043c36c522bfc891"},
		"windows/arm64": {"ollama-windows-arm64.zip", 467698014, "fe1fd4d173883f2f4cc2dee2b33df05412afdc7ca4635690a3048aaa67687984"},
		"linux/amd64":   {"ollama-linux-amd64.tar.zst", 1757318934, "af4d3fd9162092b20626fcf1c28903d45fffe4b32a58a10343121467122a802d"},
		"linux/arm64":   {"ollama-linux-arm64.tar.zst", 1822722683, "9be76f2e6c315b9d60b4a4bdcf6620e91bb742ab238f0daffb71a4c8e110aaaa"},
		"darwin/amd64":  {"ollama-darwin.tgz", 199141603, "9398294c675959cbe0e01aa87682dc01efd36a38d307eaa7ce1ba4bae040ab3c"},
		"darwin/arm64":  {"ollama-darwin.tgz", 199141603, "9398294c675959cbe0e01aa87682dc01efd36a38d307eaa7ce1ba4bae040ab3c"},
	}
)

// Engine is our copy of Ollama.
type Engine struct {
	dir string

	mu      sync.Mutex // also held while it starts
	closed  bool
	running *running
}

type running struct {
	address string
	stop    func()
	ended   chan struct{}
}

// New looks after the copy in dir. It starts when it is needed.
func New(dir string) *Engine { return &Engine{dir: dir} }

func here() file { return files[runtime.GOOS+"/"+runtime.GOARCH] }

// Can tells whether Ollama is made for this computer, and how much there is to
// download.
func Can() (size int64, ok bool) {
	f := here()
	if f.name == "" {
		return 0, false
	}
	if runtime.GOOS == "linux" { // it needs the usual system library
		loader := map[string]string{"amd64": "/lib64/ld-linux-x86-64.so.2", "arm64": "/lib/ld-linux-aarch64.so.1"}[runtime.GOARCH]
		if _, err := os.Stat(loader); err != nil {
			return 0, false
		}
	}
	return f.size, true
}

func (e *Engine) at(version string) string { return filepath.Join(e.dir, "program-"+version) }

// program finds ours, and the newest if there are two.
func (e *Engine) program() (path, version string) {
	all, _ := filepath.Glob(e.at("*"))
	for _, dir := range append(all, e.at(Version)) {
		if strings.HasSuffix(dir, unfinished) {
			continue
		}
		for _, name := range []string{"ollama.exe", "ollama", "bin/ollama"} {
			p := filepath.Join(dir, filepath.FromSlash(name))
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				path, version = p, strings.TrimPrefix(filepath.Base(dir), "program-")
			}
		}
	}
	return path, version
}

// Installed is the version that is here, or nothing.
func (e *Engine) Installed() string {
	_, v := e.program()
	return v
}

// Address starts it if needed, and tells where it answers.
func (e *Engine) Address(ctx context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return "", errors.New("YourBook is closing")
	}
	if e.running != nil {
		select {
		case <-e.running.ended: // it may have run out of memory
			e.halt()
		default:
			return e.running.address, nil
		}
	}
	program, _ := e.program()
	if program == "" {
		return "", errors.New("Ollama isn't set up here yet")
	}
	// It wants to be told a port, so this asks the system for a free one.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	address := l.Addr().String()
	l.Close()
	home := filepath.Join(e.dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	log, err := os.Create(filepath.Join(e.dir, "ollama.log"))
	if err != nil {
		return "", err
	}
	defer log.Close()
	cmd := exec.Command(program, "serve")
	cmd.Dir, cmd.Stdout, cmd.Stderr = home, log, log
	for _, v := range os.Environ() { // settings of someone's own Ollama aren't for this one
		if !strings.HasPrefix(strings.ToUpper(v), "OLLAMA_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "USERPROFILE="+home, "OLLAMA_HOST="+address, "OLLAMA_MODELS="+filepath.Join(e.dir, "models"), "OLLAMA_NO_CLOUD=1")
	kill, err := begin(cmd)
	if err != nil {
		return "", fmt.Errorf("Ollama doesn't start: %w", err)
	}
	r := &running{address: "http://" + address, ended: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(r.ended)
	}()
	r.stop = func() { kill(r.ended) }
	if err := r.ready(ctx); err != nil {
		r.stop()
		return "", err
	}
	e.running = r
	return r.address, nil
}

func (r *running) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, startTime)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.address+"/api/version", nil)
		if err != nil {
			return err
		}
		if a, err := http.DefaultClient.Do(req); err == nil {
			a.Body.Close()
			if a.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-r.ended:
			return errors.New("Ollama doesn't run on this computer")
		case <-ctx.Done():
			return errors.New("Ollama takes too long to start")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Stop ends it until it is needed again.
func (e *Engine) Stop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.halt()
}

func (e *Engine) halt() { // the caller holds mu
	if e.running != nil {
		e.running.stop()
		e.running = nil
	}
}

// Close ends it for good.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	e.halt()
	return nil
}

// Remove deletes it, and its models.
func (e *Engine) Remove() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.halt()
	return os.RemoveAll(e.dir)
}
