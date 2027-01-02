//go:build attacktest

package tests

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/ask"
	"github.com/bclml/yourbook/src/ollama"
	"github.com/bclml/yourbook/src/smart"
	"github.com/bclml/yourbook/src/think"
)

// A program that behaves like Ollama, as far as YourBook sees it.
const pretendOllama = `package main

import ("fmt"; "net/http"; "os"; "path/filepath")

func main() {
	model := filepath.Join(os.Getenv("OLLAMA_MODELS"), "one")
	http.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {})
	http.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(model); err != nil { fmt.Fprint(w, "{}"); return }
		fmt.Fprint(w, "{\"models\":[{\"name\":\"llama3.2:3b\"},{\"name\":\"llama3.2:1b\"}]}")
	})
	http.HandleFunc("/api/pull", func(w http.ResponseWriter, r *http.Request) {
		os.MkdirAll(filepath.Dir(model), 0o700); os.WriteFile(model, nil, 0o600)
		fmt.Fprint(w, "{\"status\":\"success\"}")
	})
	http.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "{\"message\":{\"content\":%q}}", os.Getenv("OLLAMA_DEBUG")+os.Args[1]+os.Getenv("OLLAMA_NO_CLOUD"))
	})
	http.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) { os.Exit(1) })
	fmt.Println(http.ListenAndServe(os.Getenv("OLLAMA_HOST"), nil))
}
`

func buildPretend(t *testing.T, dir, name, source string) string {
	t.Helper()
	write(t, dir, "main.go", source)
	exe := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if out, err := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", exe, filepath.Join(dir, "main.go")).CombinedOutput(); err != nil {
		t.Skipf("can't build the pretend program: %v %s", err, out)
	}
	return exe
}

// One press downloads Ollama, even over a connection that keeps breaking,
// checks it, starts it, and gets a model. Nothing stays when it is removed.
func TestOllamaByItself(t *testing.T) { // not parallel: it changes where Ollama comes from
	if _, ok := ollama.Can(); !ok {
		t.Skip("Ollama isn't made for this computer")
	}
	dir := t.TempDir()
	exe := buildPretend(t, dir, "ollama", pretendOllama)
	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	for name, data := range map[string][]byte{filepath.Base(exe): must(os.ReadFile(exe)), "lib/ollama/cuda_v13/big.dll": []byte("big"), "lib/ollama/small.dll": []byte("small")} {
		_, err := must(z.Create(name)).Write(data)
		check(t, err)
	}
	check(t, z.Close())
	sum := sha256.Sum256(packed.Bytes())
	good, bad := hex.EncodeToString(sum[:]), strings.Repeat("0", 64)
	var asked, cut atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		from := 0
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
		if cut.Load() == 0 { // whole
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(packed.Bytes()))
			return
		}
		// A third at a time, and then the connection breaks.
		to := min(packed.Len(), from+packed.Len()/3+1)
		if from > 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, packed.Len()-1, packed.Len()))
		}
		w.Header().Set("Content-Length", fmt.Sprint(packed.Len()-from))
		if from > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		w.Write(packed.Bytes()[from:to])
	}))
	defer site.Close()
	t.Setenv("OLLAMA_DEBUG", "someone's own setting")

	home := filepath.Join(dir, "home")
	check(t, os.Mkdir(home, 0o700))
	m := must(think.Open(filepath.Join(home, "think.json")))
	box := think.Computer{Memory: 16 << 30, Free: 100 << 30}
	ollama.Pretend(site.URL+"/", "ollama.zip", int64(packed.Len()), bad)
	check(t, m.SetUp(t.Context(), box))
	until(t, "a wrong file to be refused", func() bool { return strings.Contains(m.Getting().Problem, "damaged") })
	if m.Version() != "" || m.Settings().On {
		t.Fatal("used a file that isn't the right one")
	}
	if p := m.Plan(think.Computer{Memory: 16 << 30, Free: 1 << 30}); p.Room != 3 || m.SetUp(t.Context(), think.Computer{Memory: 16 << 30, Free: 1 << 30}) == nil {
		t.Errorf("filled the drive: %+v", p)
	}
	if m.Plan(think.Computer{Memory: 1 << 30}).Can {
		t.Error("offered to a computer that is too small")
	}

	asked.Store(0)
	cut.Store(1)
	ollama.Pretend(site.URL+"/", "ollama.zip", int64(packed.Len()), good)
	check(t, m.SetUp(t.Context(), box))
	until(t, "Ollama", func() bool { return m.Settings().On || m.Getting().Problem != "" })
	if s := m.Settings(); !s.Own || s.Model != "llama3.2:3b" || m.Version() != ollama.Version || asked.Load() != 3 {
		t.Fatalf("%+v %+v, asked %d times", s, m.Getting(), asked.Load())
	}
	var all []string
	filepath.WalkDir(filepath.Join(home, "ollama"), func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			all = append(all, filepath.Base(p))
		}
		return nil
	})
	if got := strings.Join(all, " "); strings.Contains(got, "big.dll") || strings.Contains(got, ".zip") || !strings.Contains(got, "small.dll") {
		t.Error(got)
	}
	if got, err := m.JSON(t.Context(), "", "hello"); err != nil || got != "serve1" {
		t.Errorf("%q %v", got, err)
	}

	// After YourBook starts again it is there without a download. It comes back
	// by itself after a crash, and ends together with YourBook.
	check(t, m.Close())
	if _, err := m.JSON(t.Context(), "", "hello"); err == nil {
		t.Error("it still ran after YourBook closed")
	}
	e := ollama.New(filepath.Join(home, "ollama"))
	at := must(e.Address(t.Context()))
	if a, err := http.Get(at + "/crash"); err == nil {
		a.Body.Close()
	}
	until(t, "it to come back", func() bool {
		again, err := e.Address(t.Context())
		if err != nil || again == at {
			return false
		}
		at = again
		return true
	})
	check(t, e.Close())
	if a, err := http.Get(at + "/api/version"); err == nil {
		a.Body.Close()
		t.Error("it still runs")
	}
	m = must(think.Open(filepath.Join(home, "think.json")))
	defer m.Close()
	if got, err := m.JSON(t.Context(), "", "hello"); err != nil || got != "serve1" || asked.Load() != 3 {
		t.Errorf("%q %v", got, err)
	}
	check(t, m.Remove())
	if _, err := os.Stat(filepath.Join(home, "ollama")); !os.IsNotExist(err) || m.Settings().On || m.Settings().Own {
		t.Errorf("something stayed: %v %+v", err, m.Settings())
	}
}

// The real Ollama with a real model, see the workflow "model". It downloads
// about 4 GB, so it runs only when asked to.
func TestRealOllama(t *testing.T) {
	if os.Getenv("YOURBOOK_OLLAMA") == "" {
		t.Skip("YOURBOOK_OLLAMA is not set")
	}
	dir := t.TempDir()
	m := must(think.Open(filepath.Join(dir, "think.json")))
	defer m.Close()
	memory := int64(4 << 30) // gets the small model
	if os.Getenv("YOURBOOK_OLLAMA") == "usual" {
		memory = 16 << 30
	}
	// As if it had an NVIDIA card, to unpack everything as well.
	check(t, m.SetUp(t.Context(), think.Computer{Memory: memory, NVIDIA: runtime.GOOS != "darwin"}))
	last, began := "", time.Now()
	for m.Getting().Step != "" {
		if now := m.Getting().Step; now != last {
			t.Logf("%v: %s", time.Since(began).Round(time.Second), now)
			last = now
		}
		time.Sleep(200 * time.Millisecond)
	}
	if p := m.Getting().Problem; p != "" {
		log, _ := os.ReadFile(filepath.Join(dir, "ollama", "ollama.log"))
		t.Fatalf("%s\n%s", p, log)
	}
	t.Logf("%v: ready with %+v", time.Since(began).Round(time.Second), m.Settings())
	w := ask.World{Things: []smart.Thing{{ID: "lamp", Name: "Kitchen light", Dims: true}, {ID: "fan", Name: "Fan"}}}
	for words, want := range map[string]string{
		"It is too dark in the kitchen":      "Turn on Kitchen light",
		"It is much too bright in here":      "Turn o",
		"What is the capital of France?":     "Paris",
		"How many days are there in a week?": "",
		"Quelle est la capitale du Canada ?": "Ottawa",
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		began := time.Now()
		a, err := ask.Think(ctx, m.JSON, words, w, true)
		cancel()
		t.Logf("%q after %v: %q %+v %v", words, time.Since(began).Round(100*time.Millisecond), a.Say, a.Do, err)
		if memory < 7<<30 && !strings.HasPrefix(want, "Turn") {
			want = "" // the small model doesn't know much; it only mustn't switch anything
		}
		if err != nil || !strings.Contains(a.Say, want) || (len(a.Do) > 0) != strings.HasPrefix(want, "Turn") {
			t.Errorf("%q should give %q", words, want)
		}
	}
	// The same as Home Assistant does.
	l := must(think.Lend(filepath.Join(dir, "lend.json"), "127.0.0.1", m))
	defer l.Close()
	lent := must(l.Set(true))
	r := must(http.NewRequestWithContext(t.Context(), http.MethodPost, lent.Address+"/api/chat", strings.NewReader(`{"model":"yourbook:latest","stream":true,"options":{"num_ctx":8192},"messages":[{"role":"user","content":"Turn on the kitchen light"}],"tools":[{"type":"function","function":{"name":"HassTurnOn","description":"Turns on a device","parameters":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}}]}`)))
	r.Header.Set("Authorization", "Bearer "+lent.Key)
	a := must(http.DefaultClient.Do(r))
	defer a.Body.Close()
	said := string(must(io.ReadAll(a.Body)))
	if t.Logf("%s %.600s", a.Status, said); a.StatusCode != http.StatusOK || !strings.Contains(said, "HassTurnOn") {
		t.Error("the model didn't use what Home Assistant offers")
	}
}
