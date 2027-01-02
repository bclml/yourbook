// Package think asks a language model that runs at home, such as with the free
// program Ollama, on the box itself or on another computer there. Nothing goes
// to a company. YourBook works without one; some things are smarter with it.
package think

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bclml/yourbook/src/ollama"
	"github.com/bclml/yourbook/src/store"
)

// Here is where Ollama answers when it runs on the box itself.
const Here = "http://127.0.0.1:11434"

const maxAnswer = 1 << 20

// Settings say which model to ask, and where.
type Settings struct {
	On      bool   `json:"on"`
	Address string `json:"address"`
	Model   string `json:"model"`
	Own     bool   `json:"own,omitempty"` // the Ollama that YourBook got itself, see get.go
}

// Mind is the box's language model.
type Mind struct {
	path string
	web  *http.Client
	own  *ollama.Engine

	mu      sync.Mutex
	now     Settings
	getting Getting // see get.go
}

// Open reads the settings.
func Open(path string) (*Mind, error) {
	m := &Mind{path: path, now: Settings{Address: Here}, own: ollama.New(filepath.Join(filepath.Dir(path), "ollama")), web: &http.Client{
		// It is a computer at home, so nothing may send us elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DialContext: dialHome},
	}}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &m.now)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return m, nil
}

// dialHome only connects to addresses of a home network, so that what callers
// say can't end up on the internet by a mistake in the settings.
func dialHome(ctx context.Context, network, at string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(at)
	if err != nil {
		return nil, err
	}
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range found {
		if ip = ip.Unmap(); ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
	}
	return nil, errors.New("that computer isn't in your home")
}

// Settings gives them.
func (m *Mind) Settings() Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

var goodModel = regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,100}$`)

// Set changes them, after trying whether the model is there.
func (m *Mind) Set(ctx context.Context, s Settings) error {
	s.Address = strings.TrimRight(strings.TrimSpace(s.Address), "/")
	if s.Address == "" {
		s.Address = Here
	}
	if !strings.Contains(s.Address, "://") {
		s.Address = "http://" + s.Address
	}
	u, err := url.Parse(s.Address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" {
		return errors.New("that is not an address, such as 10.0.0.5:11434")
	}
	if u.Port() == "" && u.Scheme == "http" {
		s.Address = "http://" + net.JoinHostPort(u.Hostname(), "11434")
	}
	if s.On {
		at, err := m.where(ctx, s)
		if err != nil {
			return err
		}
		models, err := m.models(ctx, at)
		if err != nil {
			return err
		}
		if s.Model == "" {
			s.Model = models[0]
		}
		if !goodModel.MatchString(s.Model) {
			return errors.New("choose a model from the list")
		}
	}
	if err := m.keep(s); err != nil {
		return err
	}
	if !s.On || !s.Own {
		m.own.Stop() // it would only take memory
	}
	return nil
}

// where is the address to ask. Our own Ollama starts when it is needed.
func (m *Mind) where(ctx context.Context, s Settings) (string, error) {
	if s.Own {
		return m.own.Address(ctx)
	}
	return s.Address, nil
}

func (m *Mind) keep(s Settings) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := store.Replace(m.path, data); err != nil {
		return err
	}
	m.now = s
	return nil
}

// ErrEmpty means that Ollama answers, but has nothing to think with.
var ErrEmpty = errors.New("Ollama is there, but has no model yet")

// Models lists those that can talk.
func (m *Mind) Models(ctx context.Context) ([]string, error) {
	s := m.Settings()
	if s.Own && !s.On && s.Model != "" {
		return []string{s.Model}, nil // it needn't start only to say so
	}
	at, err := m.where(ctx, s)
	if err != nil {
		return nil, err
	}
	return m.models(ctx, at)
}

func (m *Mind) models(ctx context.Context, at string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var got struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := m.ask(ctx, http.MethodGet, at+"/api/tags", nil, &got); err != nil {
		return nil, errors.New("no Ollama answers there")
	}
	out := []string{}
	for _, f := range got.Models {
		if goodModel.MatchString(f.Name) && !strings.Contains(f.Name, "embed") {
			out = append(out, f.Name)
		}
	}
	if len(out) == 0 {
		return nil, ErrEmpty
	}
	return out, nil
}

func (m *Mind) ask(ctx context.Context, method, at string, in, out any) error {
	a, err := m.send(ctx, method, at, in)
	if err != nil {
		return err
	}
	defer a.Body.Close()
	if a.StatusCode != http.StatusOK {
		return fmt.Errorf("the model answered with %d", a.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(a.Body, maxAnswer)).Decode(out)
}

func (m *Mind) send(ctx context.Context, method, at string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, at, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	return m.web.Do(r)
}

// ErrOff means that the person didn't connect one.
var ErrOff = errors.New("no language model is connected")

// JSON answers a question with JSON.
func (m *Mind) JSON(ctx context.Context, rules, question string) (string, error) {
	s := m.Settings()
	if !s.On {
		return "", ErrOff
	}
	at, err := m.where(ctx, s)
	if err != nil {
		return "", err
	}
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	var got struct {
		Message message `json:"message"`
	}
	err = m.ask(ctx, http.MethodPost, at+"/api/chat", map[string]any{
		"model": s.Model, "stream": false, "format": "json", "think": false, "keep_alive": "30m",
		"options":  map[string]any{"temperature": 0.2, "num_predict": 200},
		"messages": []message{{"system", rules}, {"user", question}},
	}, &got)
	return got.Message.Content, err
}
