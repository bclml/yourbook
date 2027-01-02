package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/ollama"
	"github.com/bclml/yourbook/src/places"
	"github.com/bclml/yourbook/src/think"
)

// thinking is what the page shows about the language model.
type thinking struct {
	think.Settings
	Models []string      `json:"models"`
	Empty  bool          `json:"empty"` // Ollama is there, without a model
	Here   bool          `json:"here"`  // on the box itself
	Newer  bool          `json:"newer"` // than the Ollama that YourBook got
	Plan   think.Plan    `json:"plan"`  // what one press would do
	Get    think.Getting `json:"get"`   // how that goes
}

// boxFor tells what the language model needs to know about this computer.
func (s *Server) boxFor() (c think.Computer) {
	if s.tools.Watch != nil {
		now := s.tools.Watch.Now()
		c.Memory, c.NVIDIA = now.Memory, strings.Contains(strings.ToUpper(now.Graphics), "NVIDIA")
	}
	c.Free, _ = places.Free(s.house.Root())
	return c
}

// lending sets up the language model at home, and lets Home Assistant use it
// for its voice assistant. See package think.
func (s *Server) lending(mux *http.ServeMux) error {
	mind := s.house.Mind()
	host, _, err := net.SplitHostPort(s.homeListen)
	if err != nil {
		host = ""
	}
	if s.lender, err = think.Lend(filepath.Join(s.house.Root(), "lend.json"), host, mind); err != nil {
		return err
	}
	act(s, mux, "think", func(ctx context.Context, _ *box.Box, _ none) (thinking, error) {
		if !s.runner(ctx) {
			return thinking{}, errNotRunner
		}
		out := thinking{Settings: mind.Settings(), Models: []string{}, Get: mind.Getting(), Plan: mind.Plan(s.boxFor())}
		out.Here = out.Own || out.Address == think.Here
		out.Newer = out.Own && mind.Version() != "" && mind.Version() != ollama.Version
		if out.Get.Step != "" {
			return out, nil // it is busy
		}
		if models, err := mind.Models(ctx); err == nil {
			out.Models = models
		} else {
			out.Empty = errors.Is(err, think.ErrEmpty)
		}
		return out, nil
	})
	for name, do := range map[string]func(context.Context, think.Settings) error{
		"think-set":    mind.Set,
		"think-get":    func(context.Context, think.Settings) error { return mind.Get(s.ctx, s.boxFor()) },
		"think-setup":  func(context.Context, think.Settings) error { return mind.SetUp(s.ctx, s.boxFor()) },
		"think-remove": func(context.Context, think.Settings) error { return mind.Remove() },
	} {
		act(s, mux, name, func(ctx context.Context, _ *box.Box, in think.Settings) (none, error) {
			if !s.runner(ctx) {
				return none{}, errNotRunner
			}
			return none{}, do(ctx, in)
		})
	}
	act(s, mux, "think-lent", func(ctx context.Context, _ *box.Box, _ none) (think.Lending, error) {
		if !s.runner(ctx) {
			return think.Lending{}, errNotRunner
		}
		return s.lender.State(), nil
	})
	act(s, mux, "think-lend", func(ctx context.Context, _ *box.Box, in struct {
		On bool `json:"on"`
	}) (think.Lending, error) {
		if !s.runner(ctx) {
			return think.Lending{}, errNotRunner
		}
		return s.lender.Set(in.On)
	})
	return nil
}
