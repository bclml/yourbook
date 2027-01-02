package think

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bclml/yourbook/src/ollama"
)

// One press sets up everything: the program Ollama if this computer has none, a
// model that fits its memory, and the connection between them. Nobody has to
// install anything or type commands.

// Both can also switch things for Home Assistant.
const (
	usualModel = "llama3.2:3b" // about 2 GB
	smallModel = "llama3.2:1b" // about 1.3 GB

	gb = 1 << 30
	// The download, what is unpacked from it, and the model.
	roomNVIDIA, roomUsual = 7 * gb, 4 * gb
)

// Computer is what matters about the box for this.
type Computer struct {
	Memory int64 // 0 if unknown
	NVIDIA bool
	Free   int64 // bytes on the drive
}

// fitting is the model for a computer.
func fitting(memory int64) string {
	if memory > 0 && memory < 7*gb {
		return smallModel
	}
	return usualModel
}

// Plan is what one press would do.
type Plan struct {
	Can  bool    `json:"can"`
	GB   float64 `json:"gb"`             // to download
	Room int64   `json:"room,omitempty"` // what is missing on the drive, in GB
}

// Plan tells what SetUp would do on this computer.
func (m *Mind) Plan(c Computer) Plan {
	size, ok := ollama.Can()
	if !ok || c.Memory > 0 && c.Memory < 3*gb {
		return Plan{}
	}
	if m.own.Installed() == ollama.Version {
		size = 0
	}
	p := Plan{Can: true, GB: float64(size) / 1e9}
	switch s := m.Settings(); {
	case s.Own && s.Model != "": // only the program is newer
	case fitting(c.Memory) == smallModel:
		p.GB += 1.3
	default:
		p.GB += 2
	}
	need := int64(roomUsual)
	if c.NVIDIA {
		need = roomNVIDIA
	}
	if size > 0 && c.Free > 0 && c.Free < need {
		p.Room = (need - c.Free + gb - 1) / gb
	}
	return p
}

// Steps of Getting.
const (
	StepProgram = "program"
	StepUnpack  = "unpack"
	StepModel   = "model"
)

// Getting tells how it goes.
type Getting struct {
	Step    string  `json:"step,omitempty"` // empty when nothing is going on
	Part    float64 `json:"part"`
	Problem string  `json:"problem,omitempty"`
}

// Getting says how the setup goes, if there is one.
func (m *Mind) Getting() Getting {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getting
}

func (m *Mind) step(name string, part float64) {
	m.mu.Lock()
	m.getting = Getting{Step: name, Part: part}
	m.mu.Unlock()
}

// SetUp gets Ollama onto this computer and uses it. It goes on in the
// background, and Getting tells how far it is.
func (m *Mind) SetUp(ctx context.Context, c Computer) error {
	p := m.Plan(c)
	if !p.Can {
		return errors.New("this computer is too small for a language model, or Ollama isn't made for it")
	}
	if p.Room > 0 {
		return fmt.Errorf("there is too little room. Make about %d GB free first", p.Room)
	}
	return m.background(StepProgram, func() error {
		err := m.own.Install(ctx, c.NVIDIA, func(part float64) {
			if part == 1 {
				m.step(StepUnpack, 0)
			} else {
				m.step(StepProgram, part)
			}
		})
		if err != nil {
			return err
		}
		at, err := m.own.Address(ctx)
		if err != nil {
			return err
		}
		model := fitting(c.Memory)
		if s := m.Settings(); s.Own && s.Model != "" {
			model = s.Model // it was set up before, and only the program is new
		}
		return m.pullAndUse(ctx, at, Settings{On: true, Address: m.Settings().Address, Own: true, Model: model})
	})
}

// Get has an Ollama that is there already download a model, and uses it.
func (m *Mind) Get(ctx context.Context, c Computer) error {
	s := m.Settings()
	if s.Own {
		return m.SetUp(ctx, c)
	}
	if s.Address != Here {
		c.Memory = 0 // that is another computer
	}
	return m.background(StepModel, func() error {
		return m.pullAndUse(ctx, s.Address, Settings{On: true, Address: s.Address, Model: fitting(c.Memory)})
	})
}

func (m *Mind) background(first string, do func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getting.Step != "" {
		return errors.New("it is being set up already")
	}
	m.getting = Getting{Step: first}
	go func() {
		err := do()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.getting = Getting{}
		if err != nil {
			m.getting.Problem = err.Error()
		}
	}()
	return nil
}

// Remove deletes the Ollama that YourBook got, and its models.
func (m *Mind) Remove() error {
	m.mu.Lock()
	busy, s := m.getting.Step != "", m.now
	m.mu.Unlock()
	if busy {
		return errors.New("it is being set up now")
	}
	if s.Own {
		if err := m.keep(Settings{Address: Here}); err != nil {
			return err
		}
	}
	return m.own.Remove()
}

// Close ends what YourBook started.
func (m *Mind) Close() error { return m.own.Close() }

func (m *Mind) pullAndUse(ctx context.Context, at string, s Settings) error {
	m.step(StepModel, 0)
	if err := m.pull(ctx, at, s.Model); err != nil {
		return err
	}
	return m.Set(ctx, s)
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
			return errPull // also at the end: it has to say that it is done
		}
		switch {
		case strings.Contains(now.Error, "no space"), strings.Contains(now.Error, "not enough space"):
			return errors.New("the computer with Ollama has too little room for the model")
		case now.Error != "":
			return errPull
		case now.Status == "success":
			return nil
		}
		if now.Total >= largest && now.Total > 0 {
			largest = now.Total
			m.step(StepModel, min(1, max(0, float64(now.Completed)/float64(now.Total))))
		}
	}
}

// Version is of the Ollama that YourBook got, or nothing.
func (m *Mind) Version() string { return m.own.Installed() }
