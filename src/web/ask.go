package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/bclml/yourbook/src/ask"
	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/hardware"
	"github.com/bclml/yourbook/src/house"
	"github.com/bclml/yourbook/src/smart"
	"github.com/bclml/yourbook/src/speech"
)

type askRequest struct {
	Words string `json:"words"`
	Sound []byte `json:"sound"` // instead of words
	Model string `json:"model"`
}

type asked struct {
	ask.Answer
	Hits  []box.Hit       `json:"hits,omitempty"`
	Disks []hardware.Disk `json:"disks,omitempty"`
}

type smartState struct {
	Things []smart.Thing `json:"things"`
	Scenes []smart.Scene `json:"scenes"`
	Speech speech.Status `json:"speech"`
	May    bool          `json:"may"`
	Helped bool          `json:"helped"` // another computer understands speech
}

type smartRequest struct {
	Do      []smart.Do  `json:"do"`
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Hidden  bool        `json:"hidden"`
	Kind    string      `json:"kind"`
	Address string      `json:"address"`
	Key     string      `json:"key"`
	Scene   smart.Scene `json:"scene"`
}

// hear turns speech into text, on a computer that helps the box if one can.
func (s *Server) hear(ctx context.Context, b *box.Box, wav []byte) (string, error) {
	if text, ok := b.HearElsewhere(ctx, wav); ok {
		return text, nil
	}
	return s.ear.Hear(ctx, wav)
}

// A small computer may take long to think, and nobody waits longer than this.
const thinkTime = 45 * time.Second

// answer follows the rules first. What they don't understand, and questions
// that nothing at home answers, go to the language model if there is one.
func (s *Server) answer(ctx context.Context, b *box.Box, words string, w ask.World) (out asked) {
	out.Answer = ask.Understand(words, w)
	search := func() {
		if out.Find != "" {
			out.Hits = b.Find(out.Find)
			out.Hits = out.Hits[:min(len(out.Hits), 8)]
		}
	}
	search()
	mind := s.house.Mind()
	if !mind.Settings().On || !out.Unsure && (out.Find == "" || len(out.Hits) > 0) {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, thinkTime)
	defer cancel()
	// A young person gets help with the home and their own things, but no
	// answers that a model made up.
	if a, err := ask.Think(ctx, mind.JSON, words, w, !b.Young()); err == nil {
		out = asked{Answer: a}
		search()
	}
	return out
}

// asking adds requests in plain words, and the lights and plugs at home.
func (s *Server) asking(mux *http.ServeMux, things *smart.Home) {
	ear := s.ear
	act(s, mux, "ask", func(ctx context.Context, b *box.Box, in askRequest) (out asked, err error) {
		if len(in.Sound) > 0 {
			if in.Words, err = s.hear(ctx, b, in.Sound); err != nil {
				return out, err
			}
			if in.Words == "" {
				return out, errors.New("nothing was heard. Try again, closer to the microphone")
			}
		}
		w := ask.World{}
		if s.house.May(signedIn(ctx), house.Smart) {
			w.Things, w.Scenes = things.List()
		}
		friends, err := b.Friends()
		if err != nil {
			return out, err
		}
		for _, f := range friends {
			w.Friends = append(w.Friends, ask.Friend{ID: f.ID, Name: f.Name})
		}
		out = s.answer(ctx, b, in.Words, w)
		if out.State && s.tools.Watch != nil {
			out.Disks = s.tools.Watch.Disks()
		}
		return out, nil
	})
	act(s, mux, "smart", func(ctx context.Context, b *box.Box, _ none) (out smartState, _ error) {
		out.Things, out.Scenes = things.List()
		out.Speech, out.May = ear.Status(), s.runner(ctx)
		for _, m := range b.Team() {
			out.Helped = out.Helped || m.Can.Hears
		}
		return out, nil
	})
	act(s, mux, "smart-do", func(ctx context.Context, _ *box.Box, in smartRequest) (none, error) {
		return none{}, things.Switch(ctx, in.Do)
	})
	// Setting up is for whoever runs the box.
	for path, do := range map[string]func(context.Context, smartRequest) error{
		"smart-find": func(ctx context.Context, _ smartRequest) error { _, err := things.Find(ctx); return err },
		"smart-bridge": func(ctx context.Context, in smartRequest) error {
			_, err := things.Bridge(ctx, in.Kind, in.Address, in.Key)
			return err
		},
		"smart-change": func(_ context.Context, in smartRequest) error { return things.Change(in.ID, in.Name, in.Hidden) },
		"smart-scene":  func(_ context.Context, in smartRequest) error { return things.SetScene(in.Scene) },
		"speech-get":   func(context.Context, smartRequest) error { return ear.SetUp(s.ctx, s.boxFor().Memory) },
	} {
		act(s, mux, path, func(ctx context.Context, _ *box.Box, in smartRequest) (none, error) {
			if !s.runner(ctx) {
				return none{}, errors.New("only the person who runs this box can do that")
			}
			return none{}, do(ctx, in)
		})
	}
}
