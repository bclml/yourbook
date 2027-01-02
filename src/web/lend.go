package web

import (
	"context"
	"net"
	"net/http"
	"path/filepath"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/think"
)

// lending lets Home Assistant use the box's language model for its voice
// assistant, see think.Lend.
func (s *Server) lending(mux *http.ServeMux) error {
	host, _, err := net.SplitHostPort(s.homeListen)
	if err != nil {
		host = ""
	}
	if s.lender, err = think.Lend(filepath.Join(s.house.Root(), "lend.json"), host, s.house.Mind()); err != nil {
		return err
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
