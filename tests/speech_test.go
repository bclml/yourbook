//go:build attacktest

package tests

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/phone"
	"github.com/bclml/yourbook/src/program"
	"github.com/bclml/yourbook/src/speech"
	"github.com/bclml/yourbook/src/tools"
)

const pretendWhisper = `package main

import ("fmt"; "os"; "strings")

func main() {
	if strings.Contains(strings.Join(os.Args, " "), "ggml-base.bin") { fmt.Println(" [music] Turn on the light.") }
}
`

// One press gets the program and the model, and leaves out what isn't needed.
func TestSpeechByItself(t *testing.T) { // not parallel: it changes where things come from
	if tools.Find("whisper-cli") != "" {
		t.Skip("whisper.cpp is installed here")
	}
	dir := t.TempDir()
	exe := buildPretend(t, dir, "whisper-cli", pretendWhisper)
	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	for name, data := range map[string][]byte{"Release/" + filepath.Base(exe): must(os.ReadFile(exe)), "Release/ggml.dll": []byte("a"), "Release/SDL2.dll": []byte("b"), "Release/test-vad.exe": []byte("c")} {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		_, err := must(z.CreateHeader(h)).Write(data)
		check(t, err)
	}
	check(t, z.Close())
	model := []byte("lmgg, and then the rest of it")
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".zip") {
			w.Write(packed.Bytes())
		} else {
			w.Write(model)
		}
	}))
	defer site.Close()
	file := func(name string, data []byte) program.File {
		sum := sha256.Sum256(data)
		return program.File{Title: "it", URL: name, Size: int64(len(data)), Sum: hex.EncodeToString(sum[:])}
	}
	bad := file("whisper.zip", packed.Bytes())
	bad.Sum = strings.Repeat("0", 64)
	e := speech.New(filepath.Join(dir, "speech"))
	speech.Pretend(site.URL+"/", bad, file("ggml-base.bin", model))
	check(t, e.SetUp(t.Context(), 0))
	until(t, "a wrong file to be refused", func() bool { return strings.Contains(e.Status().Problem, "damaged") })
	if e.Ready() || e.Status().Program {
		t.Fatal("used a file that isn't the right one")
	}
	speech.Pretend(site.URL+"/", file("whisper.zip", packed.Bytes()), file("ggml-base.bin", model))
	check(t, e.SetUp(t.Context(), 0))
	until(t, "the program", func() bool { return !e.Status().Busy })
	if s := e.Status(); !e.Ready() || s.Problem != "" || s.MB != 0 {
		t.Fatalf("%+v", s)
	}
	if got, err := e.Hear(t.Context(), phone.WAV(make([]byte, 3200), 16000)); err != nil || got != "Turn on the light." {
		t.Errorf("%q %v", got, err)
	}
	var all []string
	filepath.WalkDir(filepath.Join(dir, "speech"), func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			all = append(all, filepath.Base(p))
		}
		return nil
	})
	if got := strings.Join(all, " "); strings.Contains(got, "SDL2") || strings.Contains(got, "vad") || strings.Contains(got, ".zip") || !strings.Contains(got, "ggml.dll") {
		t.Error(got)
	}
}

// The real program and the real model hear what this computer's voice says.
func TestRealSpeech(t *testing.T) {
	if os.Getenv("YOURBOOK_OLLAMA") == "" {
		t.Skip("YOURBOOK_OLLAMA is not set")
	}
	e := speech.New(t.TempDir())
	if s := e.Status(); !s.Can && !s.Program {
		t.Skip("there is no speech program for this kind of computer: " + runtime.GOOS)
	}
	check(t, e.SetUp(t.Context(), 0))
	for e.Status().Busy {
		time.Sleep(200 * time.Millisecond)
	}
	if s := e.Status(); !e.Ready() {
		t.Fatalf("%+v", s)
	}
	var m speech.Mouth
	said := must(m.Say(t.Context(), "Please turn on the kitchen light."))
	twice := make([]byte, 0, 2*len(said)) // from 8000 samples a second
	for i := 0; i+1 < len(said); i += 2 {
		twice = append(twice, said[i], said[i+1], said[i], said[i+1])
	}
	got, err := e.Hear(t.Context(), phone.WAV(twice, 16000))
	if t.Logf("heard %q %v", got, err); err != nil || !strings.Contains(strings.ToLower(got), "kitchen light") {
		t.Error("that isn't what was said")
	}
}
