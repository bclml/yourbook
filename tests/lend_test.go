//go:build attacktest

package tests

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/think"
)

// Home Assistant talks to the box's model with a key. It can't do anything else
// with the computer where the model runs.
func TestHomeAssistantUsesTheModel(t *testing.T) {
	t.Parallel()
	got, more := make(chan map[string]any, 4), make(chan bool)
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			io.WriteString(w, `{"models":[{"name":"small"}]}`)
		case "/api/chat":
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			got <- in
			io.WriteString(w, `{"message":{"role":"assistant","content":"It is "},"done":false}`+"\n")
			w.(http.Flusher).Flush()
			<-more
			io.WriteString(w, `{"message":{"role":"assistant","tool_calls":[{"function":{"name":"HassTurnOn","arguments":{"name":"lamp"}}}]},"done":true}`+"\n")
		default:
			t.Errorf("%s %s reached the model's computer", r.Method, r.URL)
		}
	}))
	defer ollama.Close()
	dir := t.TempDir()
	c := startComputer(t, filepath.Join(dir, "main"), freePort(t))
	check(t, c.do("setup", map[string]string{"name": "Ana", "store": filepath.Join(dir, "ana"), "password": "ana's password"}, nil))
	var l think.Lending
	if err := c.do("think-lend", map[string]any{"on": true}, &l); err == nil {
		t.Error("lent a model that isn't there")
	}
	check(t, c.do("think-set", map[string]any{"on": true, "address": ollama.URL}, nil))
	check(t, c.do("think-lend", map[string]any{"on": true}, &l))
	if !l.On || l.Key == "" || l.Address == "" {
		t.Fatalf("%+v", l)
	}
	send := func(method, path, key, body string) *http.Response {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, l.Address+path, strings.NewReader(body))
		check(t, err)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		a, err := http.DefaultClient.Do(r)
		check(t, err)
		t.Cleanup(func() { a.Body.Close() })
		return a
	}
	// The same as Home Assistant sends.
	talk := `{"model":"yourbook:latest","messages":[{"role":"user","content":"Light on"}],"tools":[{"type":"function","function":{"name":"HassTurnOn"}}],"stream":true,"keep_alive":"-1s","options":{"num_ctx":9999999,"num_gpu":7},"think":false,"raw":true}`
	for _, key := range []string{"", "wrong", l.Key + "x"} {
		if a := send("GET", "/api/tags", key, ""); a.StatusCode != http.StatusUnauthorized {
			t.Errorf("key %q: %s", key, a.Status)
		}
		if a := send("POST", "/api/chat", key, talk); a.StatusCode != http.StatusUnauthorized {
			t.Errorf("key %q: %s", key, a.Status)
		}
	}
	tags, _ := io.ReadAll(send("GET", "/api/tags", l.Key, "").Body)
	if !strings.Contains(string(tags), `"model":"yourbook:latest"`) || strings.Contains(string(tags), "small") {
		t.Errorf("%s", tags)
	}
	for _, to := range []string{"POST /api/pull", "DELETE /api/delete", "POST /api/generate", "POST /api/chat/../pull", "GET /"} {
		method, path, _ := strings.Cut(to, " ")
		if a := send(method, path, l.Key, `{"model":"small"}`); a.StatusCode == http.StatusOK {
			t.Errorf("%s: %s", to, a.Status)
		}
	}
	if a := send("POST", "/api/chat", l.Key, strings.Replace(talk, "yourbook", "other", 1)); a.StatusCode != http.StatusNotFound {
		t.Error(a.Status)
	}

	a := send("POST", "/api/chat", l.Key, talk)
	first := make([]byte, 200)
	n, err := a.Body.Read(first) // before the rest is there
	if check(t, err); !strings.Contains(string(first[:n]), "It is ") {
		t.Errorf("%s", first[:n])
	}
	close(more)
	if rest, err := io.ReadAll(a.Body); err != nil || !strings.Contains(string(rest), "HassTurnOn") {
		t.Errorf("%s %v", rest, err)
	}
	select {
	case in := <-got:
		o := in["options"].(map[string]any)
		if in["model"] != "small" || in["keep_alive"] != "30m" || in["stream"] != true || in["think"] != false || in["tools"] == nil || in["raw"] != nil || o["num_ctx"] != 32768.0 || o["num_gpu"] != nil {
			t.Errorf("%v", in)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the model wasn't asked")
	}

	// A new key ends the old one, and the key isn't shown or kept.
	old := l
	check(t, c.do("think-lend", map[string]any{"on": true}, &l))
	if l.Address != old.Address || send("GET", "/api/tags", old.Key, "").StatusCode != http.StatusUnauthorized || send("GET", "/api/tags", l.Key, "").StatusCode != http.StatusOK {
		t.Errorf("%+v", l)
	}
	var now think.Lending
	if check(t, c.do("think-lent", map[string]any{}, &now)); !now.On || now.Key != "" {
		t.Errorf("%+v", now)
	}
	check(t, c.do("think-lend", map[string]any{"on": false}, &now))
	if _, err := http.Get(l.Address + "/api/tags"); now.On || err == nil {
		t.Error("still open")
	}
}

// Ollama has no model at first. One press gets one, and uses it.
func TestGettingAModel(t *testing.T) {
	t.Parallel()
	var has atomic.Bool
	fail, more := atomic.Bool{}, make(chan bool)
	fail.Store(true)
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/tags" && has.Load():
			io.WriteString(w, `{"models":[{"name":"llama3.2:3b"}]}`)
		case r.URL.Path == "/api/tags":
			io.WriteString(w, `{"models":[]}`)
		case r.URL.Path == "/api/pull" && fail.Load():
			io.WriteString(w, `{"status":"pulling manifest"}`+"\n"+`{"error":"write: no space left on device"}`+"\n")
		case r.URL.Path == "/api/pull":
			io.WriteString(w, `{"status":"pulling a","total":1000,"completed":500}`+"\n"+`{"status":"pulling b","total":10,"completed":10}`+"\n")
			w.(http.Flusher).Flush()
			<-more
			has.Store(true)
			io.WriteString(w, `{"status":"success"}`+"\n")
		}
	}))
	defer ollama.Close()
	m, err := think.Open(filepath.Join(t.TempDir(), "think.json"))
	check(t, err)
	check(t, m.Set(t.Context(), think.Settings{Address: ollama.URL}))
	if _, err := m.Models(t.Context()); !errors.Is(err, think.ErrEmpty) {
		t.Error(err)
	}
	if m.Get(t.Context(), "someone/else:huge") == nil {
		t.Error("got a model that isn't offered")
	}
	check(t, m.Get(t.Context(), "llama3.2:3b"))
	until(t, "the problem", func() bool { return strings.Contains(m.Getting().Problem, "too little room") })
	if m.Settings().On {
		t.Error("switched on without a model")
	}
	fail.Store(false)
	check(t, m.Get(t.Context(), "llama3.2:3b"))
	until(t, "half of it", func() bool { return m.Getting().Part == 0.5 })
	if m.Get(t.Context(), "llama3.2:1b") == nil {
		t.Error("two at once")
	}
	close(more)
	until(t, "the model", func() bool { return m.Settings().On })
	if s := m.Settings(); s.Model != "llama3.2:3b" || s.Address != ollama.URL {
		t.Errorf("%+v", s)
	}
	until(t, "the end", func() bool { return m.Getting() == think.Getting{} })
}
