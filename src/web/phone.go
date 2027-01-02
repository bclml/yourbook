package web

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/phone"
	"github.com/bclml/yourbook/src/think"
)

type phoneRequest struct {
	ID     string `json:"id"`
	Number string `json:"number"`
	Key    string `json:"key"`
	Sound  []byte `json:"sound"`
}

// emergency tells the page to offer the phone's own dialer.
type emergency struct {
	Emergency string `json:"emergency,omitempty"`
}

// phone adds the actions for ordinary phone calls.
func (s *Server) phone(mux *http.ServeMux) {
	act(s, mux, "phone", func(_ context.Context, b *box.Box, _ none) (phone.Now, error) { return b.Phone().Now(), nil })
	act(s, mux, "phone-set", func(_ context.Context, b *box.Box, in phone.Account) (none, error) { return none{}, b.Phone().Set(in) })
	act(s, mux, "phone-dial", func(_ context.Context, b *box.Box, in phoneRequest) (emergency, error) {
		err := b.Phone().Dial(in.Number)
		if errors.Is(err, phone.ErrEmergency) {
			return emergency{phone.Dialed(in.Number)}, nil
		}
		return emergency{}, err
	})
	act(s, mux, "phone-answer", func(_ context.Context, b *box.Box, in phoneRequest) (none, error) {
		return none{}, b.Phone().Answer(in.ID)
	})
	act(s, mux, "phone-end", func(_ context.Context, b *box.Box, in phoneRequest) (none, error) {
		b.Phone().Hangup(in.ID)
		return none{}, nil
	})
	act(s, mux, "phone-press", func(_ context.Context, b *box.Box, in phoneRequest) (none, error) {
		return none{}, b.Phone().Press(in.ID, in.Key)
	})
	act(s, mux, "phone-forget", func(_ context.Context, b *box.Box, in phoneRequest) (none, error) {
		return none{}, b.Phone().Forget(in.ID)
	})
	act(s, mux, "phone-greeting", func(_ context.Context, b *box.Box, in phoneRequest) (none, error) {
		return none{}, b.Phone().SetGreeting(half(in.Sound))
	})
	act(s, mux, "phone-menu", func(_ context.Context, b *box.Box, in phone.Menu) (none, error) { return none{}, b.Phone().SetMenu(in) })
	act(s, mux, "phone-through", func(_ context.Context, b *box.Box, in phoneRequest) (none, error) {
		return none{}, b.Phone().PutThrough(in.ID, in.Number)
	})
	// A language model at home, which makes the assistant cleverer.
	act(s, mux, "think", func(ctx context.Context, _ *box.Box, _ none) (thinking, error) {
		if !s.runner(ctx) {
			return thinking{}, errNotRunner
		}
		out := thinking{Settings: s.house.Mind().Settings(), Models: []string{}}
		out.Here, out.Get = out.Address == think.Here, s.house.Mind().Getting()
		if models, err := s.house.Mind().Models(ctx); err == nil {
			out.Models = models
		} else if errors.Is(err, think.ErrEmpty) {
			out.Empty, out.Offers = true, think.Offers
		}
		return out, nil
	})
	act(s, mux, "think-set", func(ctx context.Context, _ *box.Box, in think.Settings) (none, error) {
		if !s.runner(ctx) {
			return none{}, errNotRunner
		}
		return none{}, s.house.Mind().Set(ctx, in)
	})
	act(s, mux, "think-get", func(ctx context.Context, _ *box.Box, in think.Settings) (none, error) {
		if !s.runner(ctx) {
			return none{}, errNotRunner
		}
		return none{}, s.house.Mind().Get(s.ctx, in.Model)
	})
	s.house.Desk().Teach(s.hearCall, s.canHear)
	act(s, mux, "phone-text", func(ctx context.Context, b *box.Box, in phoneRequest) (none, error) {
		return none{}, b.Phone().ToText(ctx, in.ID, func(ctx context.Context, samples []byte) (string, error) { return s.hear(ctx, b, twice(samples)) })
	})
	act(s, mux, "phone-of", func(ctx context.Context, b *box.Box, in phoneRequest) (phoneRequest, error) {
		number, err := b.Phone().Number(ctx, in.ID)
		return phoneRequest{Number: number}, err
	})
	s.reads(mux, "phone-voice", func(b *box.Box, w http.ResponseWriter, r *http.Request) error {
		data, err := b.Phone().Voice(r.URL.Query().Get("id"))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "audio/wav")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(data)))
		return nil
	})
	mux.HandleFunc("POST /api/phone-say", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.house.Box(signedIn(r.Context()))
		if err == nil {
			var sound []byte
			if sound, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 8192)); err == nil {
				err = b.Phone().Say(sound)
			}
		}
		if err != nil {
			answer(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	s.reads(mux, "phone-hear", func(b *box.Box, w http.ResponseWriter, r *http.Request) error {
		sound, over, err := b.Phone().Hear()
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		control := http.NewResponseController(w)
		if control.Flush() != nil {
			return nil
		}
		for {
			select {
			case piece := <-sound:
				if _, err := w.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(piece))), piece...)); err != nil || control.Flush() != nil {
					return nil // the page was closed
				}
			case <-over:
				return nil
			case <-r.Context().Done():
				return nil
			case <-s.ctx.Done():
				return nil
			}
		}
	})
}

type thinking struct {
	think.Settings
	Models []string          `json:"models"`
	Empty  bool              `json:"empty"` // Ollama is there, without a model
	Here   bool              `json:"here"`  // on the box itself
	Offers map[string]string `json:"offers,omitempty"`
	Get    think.Getting     `json:"get"`
}

// open lists the sections that are open now.
func (s *Server) open() (out []*box.Box) {
	for _, p := range s.house.People() {
		if b, err := s.house.Box(p.ID); err == nil {
			out = append(out, b)
		}
	}
	return out
}

// hearCall turns what a caller said into text, on another computer of the box
// if one helps with that.
func (s *Server) hearCall(ctx context.Context, samples []byte) (string, error) {
	wav := twice(samples)
	for _, b := range s.open() {
		if text, ok := b.HearElsewhere(ctx, wav); ok {
			return text, nil
		}
	}
	return s.ear.Hear(ctx, wav)
}

func (s *Server) canHear() bool {
	if s.ear.Ready() {
		return true
	}
	for _, b := range s.open() {
		for _, m := range b.Team() {
			if m.Can.Hears {
				return true
			}
		}
	}
	return false
}

// half takes a WAV file of 16000 samples a second from the page, and gives the
// samples of a phone line.
func half(wav []byte) []byte {
	if len(wav) <= 44 {
		return nil
	}
	wav = wav[44:]
	out := make([]byte, 0, len(wav)/2)
	for ; len(wav) >= 4; wav = wav[4:] {
		a, b := int16(binary.LittleEndian.Uint16(wav)), int16(binary.LittleEndian.Uint16(wav[2:]))
		out = binary.LittleEndian.AppendUint16(out, uint16(int16((int(a)+int(b))/2)))
	}
	return out
}

// twice makes the file that speech recognition wants.
func twice(samples []byte) []byte {
	out := make([]byte, 0, 2*len(samples))
	for ; len(samples) >= 2; samples = samples[2:] {
		out = append(append(out, samples[:2]...), samples[:2]...)
	}
	return phone.WAV(out, 16000)
}
