package think

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bclml/yourbook/src/netinfo"
	"github.com/bclml/yourbook/src/store"
)

// Home Assistant can use the box's language model for its voice assistant.
// It already knows how to talk to Ollama, with an address and a key, so the box
// answers like an Ollama that has exactly one model. That way Home Assistant
// needs no add-on.
//
// Ollama itself has no key and lets anyone fetch or delete models. This passes
// on one thing only, a chat, and only with the key. Like Ollama it isn't
// encrypted, so it answers the home network only.

const (
	lendPort = 4755
	// LentModel is the name that Home Assistant sees. It stays the same when
	// someone chooses another model in YourBook.
	LentModel = "yourbook:latest"

	maxTalk     = 8 << 20 // the talk so far, and what Home Assistant can do
	atOnce      = 2       // more at the same time only makes all of them slow
	longestTalk = 5 * time.Minute
	maxContext  = 32768 // or a mistake in a setting fills the computer's memory
)

type lent struct {
	On   bool   `json:"on"`
	Port int    `json:"port"`
	Key  string `json:"key"` // its SHA-256; the key itself is shown once
}

// Lender lets Home Assistant use the model.
type Lender struct {
	file, host string
	mind       *Mind
	busy       chan struct{}

	mu     sync.Mutex
	saved  lent
	server *http.Server
}

// Lend opens it again if it was on. Host is where to listen.
func Lend(file, host string, mind *Mind) (*Lender, error) {
	l := &Lender{file: file, host: host, mind: mind, busy: make(chan struct{}, atOnce)}
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &l.saved)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the language model for Home Assistant: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.saved.On {
		_ = l.listen() // another program has the port; State says it is off
	}
	return l, nil
}

// Close stops it until the box runs again.
func (l *Lender) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stop()
}

func (l *Lender) stop() (err error) { // the caller holds mu
	if l.server != nil {
		err = l.server.Close()
		l.server = nil
	}
	return err
}

func (l *Lender) listen() error { // the caller holds mu
	if l.server != nil {
		return nil
	}
	port := l.saved.Port
	if port == 0 {
		port = lendPort
	}
	at, err := net.Listen("tcp", net.JoinHostPort(l.host, strconv.Itoa(port)))
	if err != nil && l.saved.Port == 0 {
		at, err = net.Listen("tcp", net.JoinHostPort(l.host, "0"))
	}
	if err != nil {
		return fmt.Errorf("Home Assistant can't be let in: %w", err)
	}
	l.saved.Port = at.Addr().(*net.TCPAddr).Port // Home Assistant keeps the address
	l.server = &http.Server{Handler: l, ReadHeaderTimeout: 20 * time.Second, ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	go l.server.Serve(at)
	return nil
}

// Lending is what whoever runs the box sees.
type Lending struct {
	On      bool   `json:"on"`
	Address string `json:"address"`
	Key     string `json:"key,omitempty"` // only right after it was made
}

// State says how it is now.
func (l *Lender) State() Lending {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := Lending{On: l.server != nil}
	if !out.On {
		return out
	}
	host := l.host
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = netinfo.AtHome()
	}
	if host != "" {
		out.Address = "http://" + net.JoinHostPort(host, strconv.Itoa(l.saved.Port))
	}
	return out
}

// Set switches it on or off. Each time it is switched on there is a new key, and
// the one from before stops working.
func (l *Lender) Set(on bool) (Lending, error) {
	if on && !l.mind.Settings().On {
		return Lending{}, ErrOff
	}
	key := ""
	l.mu.Lock()
	before := l.saved
	l.saved.On, l.saved.Key = on, ""
	var err error
	if on {
		key = rand.Text()
		l.saved.Key = hashed(key)
		err = l.listen()
	} else {
		err = l.stop()
	}
	if err == nil {
		var data []byte
		if data, err = json.Marshal(l.saved); err == nil {
			err = store.Replace(l.file, data)
		}
	}
	if err != nil {
		l.saved = before
		if !before.On {
			_ = l.stop()
		}
	}
	l.mu.Unlock()
	if err != nil {
		return Lending{}, err
	}
	out := l.State()
	out.Key = key
	return out, nil
}

func hashed(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (l *Lender) knows(r *http.Request) bool {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	l.mu.Lock()
	on, want := l.saved.On, l.saved.Key
	l.mu.Unlock()
	return ok && on && want != "" && subtle.ConstantTimeCompare([]byte(hashed(strings.TrimSpace(key))), []byte(want)) == 1
}

// refuse answers the way Ollama does, so Home Assistant shows the words.
func refuse(w http.ResponseWriter, status int, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": why})
}

func atHome(remote string) bool {
	a, err := netip.ParseAddrPort(remote)
	ip := a.Addr().Unmap()
	return err == nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

func (l *Lender) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	switch to := r.Method + " " + r.URL.Path; {
	case !atHome(r.RemoteAddr):
		refuse(w, http.StatusForbidden, "only for the home network")
	case !l.knows(r):
		refuse(w, http.StatusUnauthorized, "this needs the key from YourBook")
	case to == "GET /api/tags":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{map[string]any{
			"name": LentModel, "model": LentModel, "modified_at": "2027-01-01T00:00:00Z", "size": 0, "digest": "", "details": map[string]any{},
		}}})
	case to == "POST /api/chat":
		l.talk(w, r)
	default: // fetching and deleting models, above all
		refuse(w, http.StatusNotFound, "YourBook lends its model for talking only")
	}
}

// chat is what may be passed on. Anything else that comes is left out.
type chat struct {
	Model     string          `json:"model"`
	Messages  json.RawMessage `json:"messages,omitempty"`
	Tools     json.RawMessage `json:"tools,omitempty"`
	Format    json.RawMessage `json:"format,omitempty"`
	Think     json.RawMessage `json:"think,omitempty"`
	Stream    *bool           `json:"stream,omitempty"`
	KeepAlive string          `json:"keep_alive"`
	Options   struct {
		Context     int      `json:"num_ctx,omitempty"`
		Most        int      `json:"num_predict,omitempty"`
		Temperature *float64 `json:"temperature,omitempty"`
	} `json:"options"`
}

func (l *Lender) talk(w http.ResponseWriter, r *http.Request) {
	// How long the model stays in memory is ours to say, and comes as a number
	// or as text, so it is read as anything.
	var in struct {
		chat
		KeepAlive any `json:"keep_alive"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTalk)).Decode(&in); err != nil {
		refuse(w, http.StatusBadRequest, "that can't be read")
		return
	}
	if name, _, _ := strings.Cut(in.Model, ":"); name != "yourbook" {
		refuse(w, http.StatusNotFound, "choose the model yourbook")
		return
	}
	s := l.mind.Settings()
	if !s.On {
		refuse(w, http.StatusServiceUnavailable, "no language model is connected to YourBook")
		return
	}
	select {
	case l.busy <- struct{}{}:
		defer func() { <-l.busy }()
	case <-r.Context().Done():
		return
	}
	out := in.chat
	out.Model, out.KeepAlive = s.Model, "30m"
	out.Options.Context = max(0, min(out.Options.Context, maxContext))
	ctx, cancel := context.WithTimeout(r.Context(), longestTalk)
	defer cancel()
	at, err := l.mind.where(ctx, s)
	if err != nil {
		refuse(w, http.StatusBadGateway, "the language model doesn't answer")
		return
	}
	a, err := l.mind.send(ctx, http.MethodPost, at+"/api/chat", out)
	if err != nil {
		refuse(w, http.StatusBadGateway, "the language model doesn't answer")
		return
	}
	defer a.Body.Close()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(a.StatusCode)
	// Word by word, so that the voice can start before the answer is complete.
	flush, part := http.NewResponseController(w), make([]byte, 16<<10)
	for {
		n, err := a.Body.Read(part)
		if n > 0 {
			if _, err := w.Write(part[:n]); err != nil {
				return
			}
			_ = flush.Flush()
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			panic(http.ErrAbortHandler) // so that half an answer isn't taken for a whole one
		}
	}
}
