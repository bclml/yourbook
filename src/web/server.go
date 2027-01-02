// Package web serves the page people use. It only accepts browsers on the same
// computer, and each person signs in to their own section.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"

	"github.com/bclml/yourbook/src/books"
	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/hardware"
	"github.com/bclml/yourbook/src/homelink"
	"github.com/bclml/yourbook/src/house"
	"github.com/bclml/yourbook/src/machine"
	"github.com/bclml/yourbook/src/maps"
	"github.com/bclml/yourbook/src/online"
	"github.com/bclml/yourbook/src/places"
	"github.com/bclml/yourbook/src/replay"
	"github.com/bclml/yourbook/src/same"
	"github.com/bclml/yourbook/src/smart"
	"github.com/bclml/yourbook/src/speech"
	"github.com/bclml/yourbook/src/think"
	"github.com/bclml/yourbook/src/visitors"
)

//go:embed static
var static embed.FS

const maxRequest = 1 << 20

// Server is the page and the sections behind it.
type Server struct {
	house   *house.House
	address string
	key     string
	replay  *replay.Keeper // what was played from other boxes
	cookie  string         // browsers share cookies between ports, so this names ours
	routes  http.Handler
	ctx     context.Context
	stop    context.CancelFunc
	tasks   sync.WaitGroup

	mu       sync.Mutex
	sessions map[string]string // person, by secret cookie
	using    *using            // the house's box, if this computer uses one
	door     *homelink.Door

	doorProblem error
	storeFor    func(person string) string
	homeListen  string
	brought     brought
	headless    bool
	machine     *machine.Machine // nil except on the YourBook system
	tools       Tools
	window      window
	folders     *same.Keeper
	maps        *maps.Shelf
	ear         *speech.Ear
	copyIn      string // for tests, see Options
	books       *books.Shelf
	guests      *visitors.Service
	lender      *think.Lender // the language model, for Home Assistant
	pocket      *pocket       // a phone's own radio
	app         bool          // this is the phone app, which tells its name
}

// Options are for the computers at home. Empty ones have sensible defaults.
type Options struct {
	HomeListen string
	// StoreFor chooses the backup folder of someone who joins from another
	// computer, and so cannot choose one here.
	StoreFor func(person string) string
	// Machine is set on the YourBook system, which is run from another computer.
	Machine *machine.Machine
	// Headless is set where there is no screen, such as in a container. Then
	// the person who runs the box does everything from another computer.
	Headless bool
	Tools    Tools
	// CopyIn is where this computer keeps a copy of the box it helps, instead
	// of on the drive with the most room.
	CopyIn string
}

// New prepares the page for the people who share a box.
func New(h *house.House, address net.Addr, o Options) (*Server, error) {
	tcp, ok := address.(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		return nil, errors.New("your page must stay on this computer: use a 127.0.0.1 address")
	}
	s := &Server{house: h, address: tcp.String(), sessions: map[string]string{}, key: rand.Text(), cookie: fmt.Sprintf("ownbook-%d", tcp.Port), machine: o.Machine, headless: o.Headless, tools: o.Tools, copyIn: o.CopyIn}
	s.ear = speech.New(filepath.Join(h.Root(), "speech"))
	s.ctx, s.stop = context.WithCancel(context.Background())
	files, err := fs.Sub(static, "static")
	if err != nil {
		return nil, err
	}
	s.app = os.Getenv("YOURBOOK_NAME") != ""
	s.pocket = openPocket(h.Root(), slog.Warn)
	if s.replay, err = replay.Open(filepath.Join(h.Root(), "replay"), freeAt); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(files)) // without a method, or it clashes with "/api/channel/"
	s.api(mux)
	s.people(mux)
	s.athome(mux)
	s.library(mux)
	s.uploads(mux)
	s.machineActions(mux)
	s.groups(mux)
	s.albums(mux)
	s.keeping(mux)
	s.desk(mux)
	s.shop(mux)
	s.music(mux)
	s.pages(mux)
	s.shelf(mux)
	things := smart.Open(filepath.Join(h.Root(), "smart.json"))
	s.asking(mux, things)
	s.phone(mux)
	s.radio(mux)
	s.pocketRadio(mux, s.askHere)
	s.made(mux)
	s.together(mux)
	s.browsing(mux, s.readerHere)
	s.watching(mux)
	// On the computer a box runs on, only the person who runs it; from another
	// computer, the same, and only if the box has no screen of its own.
	running := func(r *http.Request) bool { return s.runner(r.Context()) && !s.elsewhere(r.Context()) }
	// What other computers are good for is no secret.
	act(s, mux, "gear/find", func(_ context.Context, _ *box.Box, in gearRequest) ([]hardware.Answer, error) {
		return hardware.Find(in.Words), nil
	})
	act(s, mux, "gear/judge", func(_ context.Context, _ *box.Box, in gearRequest) (hardware.Answer, error) {
		return hardware.Judge(in.Bits, in.Memory, in.Bays), nil
	})
	s.hardware(mux, "gear", running)
	s.hardware(mux, "gear-here", running)
	s.recovery(mux)
	s.rescues(mux)
	s.features(mux)
	s.whereRoutes(mux)
	s.online(mux)
	s.routes = http.NewCrossOriginProtection().Handler(s.gate(mux))
	if s.storeFor = o.StoreFor; s.storeFor == nil {
		s.storeFor = func(person string) string {
			if drives := places.Drives(person); len(drives) > 0 {
				return drives[0].Store
			}
			return ""
		}
	}
	remote, err := homelink.Saved(h.Root())
	if err != nil {
		return nil, err
	}
	if err := s.startSame(); err != nil {
		return nil, err
	}
	if err := s.use(remote); err != nil {
		return nil, err
	}
	if o.HomeListen == "" {
		o.HomeListen = homelink.DefaultListen
	}
	s.homeListen = o.HomeListen
	if err := s.visiting(mux, things); err != nil {
		return nil, err
	}
	if err := s.lending(mux); err != nil {
		return nil, err
	}
	s.door, err = homelink.NewDoor(h.Root(), o.HomeListen, http.HandlerFunc(s.device))
	if s.door == nil {
		return nil, err
	}
	h.OnEnter(s.door.Enter)
	s.doorProblem = err // the page still works on this computer
	return s, nil
}

// URL opens the page and signs this browser in. It changes on every start.
func (s *Server) URL() string { return "http://" + s.address + "/?key=" + s.key }

// Close stops every section.
func (s *Server) Close() error {
	s.stop()
	err := errors.Join(s.door.Close(), s.guests.Close(), s.lender.Close(), s.pocket.Close(), s.replay.Close())
	if u := s.usingNow(); u != nil {
		u.agent.Close()
		err = errors.Join(err, u.away.Close())
		u.remote.Close()
	}
	s.folders.Close()
	s.tasks.Wait()
	err = errors.Join(err, s.house.Close())
	if s.machine != nil { // last, because sections read the old folders
		err = errors.Join(err, s.machine.Close())
	}
	return err
}

func (s *Server) matches(key string) bool {
	return subtle.ConstantTimeCompare([]byte(key), []byte(s.key)) == 1
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	secure(w.Header())
	// A website can point its own name at this computer, so check ours was used.
	if r.Host != s.address {
		http.Error(w, "wrong address", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == online.BackPath {
		showBackPage(w)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/" && s.matches(r.URL.Query().Get("key")) {
		http.SetCookie(w, &http.Cookie{
			Name: s.cookie, Value: s.key, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	// The program was opened again while this one runs. A website can't ask for
	// this, as it doesn't know the key.
	if r.Method == http.MethodPost && r.URL.Path == "/" && s.matches(r.URL.Query().Get("key")) {
		page, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			http.Error(w, "that address is too long", http.StatusBadRequest)
			return
		}
		if !s.PrefersWindow() {
			http.Error(w, "open it in a browser", http.StatusNotImplemented)
			return
		}
		if err := s.OpenWindow(r.Context(), string(page)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	cookie, err := r.Cookie(s.cookie)
	if err != nil || !s.matches(cookie.Value) {
		http.Error(w, "Open your page with the link YourBook printed when it started.", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limitFor(r.URL.Path))
	if s.passOn(w, r) {
		return
	}
	s.routes.ServeHTTP(w, s.withPerson(r))
}

func secure(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; media-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

// DoorProblem is why computers at home cannot connect, if they should.
func (s *Server) DoorProblem() error { return s.doorProblem }

// handle adds an action that reads a JSON request and answers with JSON.
func handle[In, Out any](mux *http.ServeMux, path string, do func(http.ResponseWriter, *http.Request, In) (Out, error)) {
	mux.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
		var in In
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&in); err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"error": "the request was not understood"})
			return
		}
		out, err := do(w, r, in)
		if err != nil {
			answer(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		answer(w, http.StatusOK, out)
	})
}

// act is handle for actions in the signed-in person's own section.
func act[In, Out any](s *Server, mux *http.ServeMux, path string, do func(context.Context, *box.Box, In) (Out, error)) {
	handle(mux, path, func(_ http.ResponseWriter, r *http.Request, in In) (Out, error) {
		b, err := s.house.Box(signedIn(r.Context()))
		if err != nil {
			var nothing Out
			return nothing, err
		}
		return do(r.Context(), b, in)
	})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if list := reflect.ValueOf(v); list.Kind() == reflect.Slice && list.IsNil() {
		v = []string{} // the page expects an empty list, and not null
	}
	json.NewEncoder(w).Encode(v)
}
