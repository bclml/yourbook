package think

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Ollama comes without a model. YourBook can ask it to get one, so that nobody
// has to type commands. Ollama downloads, checks and keeps it.

// Offers are models that can also switch things for Home Assistant.
var Offers = map[string]string{
	"llama3.2:3b": "a model, about 2 GB: good on most computers",
	"llama3.2:1b": "a small model, about 1.3 GB: quicker on a slow computer",
}

// Getting tells how a download goes.
type Getting struct {
	Busy    bool    `json:"busy"`
	Part    float64 `json:"part"`
	Problem string  `json:"problem,omitempty"`
}

// Getting says how the download goes, if there is one.
func (m *Mind) Getting() Getting {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getting
}

// Get has Ollama download a model in the background, and then uses it.
func (m *Mind) Get(ctx context.Context, name string) error {
	if Offers[name] == "" {
		return errors.New("choose one of the models")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getting.Busy {
		return errors.New("a model is being downloaded already")
	}
	m.getting = Getting{Busy: true}
	at := m.now.Address
	go func() {
		err := m.pull(ctx, at, name)
		if err == nil {
			err = m.Set(ctx, Settings{On: true, Address: at, Model: name})
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.getting = Getting{}
		if err != nil {
			m.getting.Problem = err.Error()
		}
	}()
	return nil
}

var errPull = errors.New("the model can't be downloaded right now. Try again later; it goes on where it stopped")

func (m *Mind) pull(ctx context.Context, at, name string) error {
	a, err := m.send(ctx, http.MethodPost, at+"/api/pull", map[string]any{"model": name, "stream": true})
	if err != nil {
		return errPull
	}
	defer a.Body.Close()
	if a.StatusCode != http.StatusOK {
		return errPull
	}
	// It comes in several files. One is nearly all of it, and the others
	// would only make the bar jump.
	var largest int64
	for lines := json.NewDecoder(a.Body); ; {
		var now struct {
			Status, Error    string
			Total, Completed int64
		}
		if err := lines.Decode(&now); err != nil {
			return errPull // also io.EOF: it has to say that it is done
		}
		switch {
		case strings.Contains(now.Error, "no space"):
			return errors.New("the computer with Ollama has too little room for it")
		case now.Error != "":
			return errPull
		case now.Status == "success":
			_, _ = io.Copy(io.Discard, io.LimitReader(a.Body, 1<<10))
			return nil
		}
		if now.Total >= largest && now.Total > 0 {
			largest = now.Total
			m.mu.Lock()
			m.getting.Part = min(1, max(0, float64(now.Completed)/float64(now.Total)))
			m.mu.Unlock()
		}
	}
}
