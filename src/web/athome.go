package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/homelink"
)

// fromHome lists everything a linked computer may ask for. YourBook can read any
// folder on the computer it runs on, so nothing that names a folder is here:
// otherwise people could open each other's files through it.
var fromHome = map[string]bool{}

func init() {
	for _, name := range strings.Fields(`page setup signin first back signout join-code join-ask join-wait join-answer person-features password
		whoami greet news versions library library/file library/small library/picture library/shared library/play library/change library/add library-text snapshot piece computer-pass away-card
		together upload/folder-news upload/folder-put upload/folder-piece upload/job-next upload/job-piece upload/job-done
		upload/job-listen upload/copy-list upload/copy-file upload/copy-done upload/progress live
		upload/ready upload/latest upload/piece upload/finish upload/same
		helper invite join accept switches remove post unpost post-save react media mail-file voice-message send send-voice young-answer grown-up
		group-new group-invite group-expel group-channel group-channel-del group-close group-leave group-say
		keep-at check-backup move-over keep-shared elsewhere elsewhere-look elsewhere-change elsewhere-delete albums album/small album/file album-new album-people album-leave album-add album-drop album-say album-close album-keep space
		router call call-decline voice-enter voice-leave voice-say voice-show voice-inside voice-hear group-helper
		watch-list watch-video watch-thumb watch-ad watch-seen watch-follow watch-open watch-page watch-code watch-report watch-share
		watch-settings watch-unfollow watch-refresh watch-keep channel-start channel-add
		visitors visitors-set safety forgot forgot-ask forgot-pin rescue-set rescue-refuse trusted heir help-number help-answer replace-begin replace-finish carrying holding qr
		online-list online-connect online-finish online-remove online-copy
		desk desk-shared desk-dates desk-open desk-save desk-share desk-delete desk-earlier desk-back
		shop shop-visit shop-front shop-put shop-drop shop-move shop-buy shop-cancel shop-rate shop-photo shop-file
		music music-put music-drop music-friends music-play
		find pages-find pages-seen pages-copy pages-save pages-set pages-forget pages-rules pages-rules-set pages-read
		maps maps-find maps-count maps-fetch maps-stop maps-drop maps-tile books books-find
		radio radio-name radio-hello radio-say radio-block radio-join radio-drop radio-seen radio-setup radio-use radio-link radio-pair
		ask smart smart-do smart-find smart-bridge smart-change smart-scene speech-get
		phone phone-set phone-dial phone-answer phone-end phone-press phone-forget phone-greeting phone-text phone-of phone-voice phone-say phone-hear phone-menu phone-through think think-set think-get think-setup think-remove think-lent think-lend
		dos dos-add dos-remove dos-give dos-disk guests guest-link guest-stop home-only pdf pdf-make pdf-sign pdf-page library-batch library-batch-now podcasts podcast-follow podcast-fetch podcast-mark podcast-change podcast-play
		gear/find gear/judge`) {
		fromHome["/api/"+name] = true
	}
}

// device serves a linked computer, whose connection was already checked.
func (s *Server) device(w http.ResponseWriter, r *http.Request) {
	if homelink.Browser(r.Context()) && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, studioPath) && !strings.HasPrefix(r.URL.Path, bookPath) {
		secure(w.Header())
		s.routes.ServeHTTP(w, r) // the page itself, which other computers have already
		return
	}
	if !fromHome[r.URL.Path] && !strings.HasPrefix(r.URL.Path, studioPath) && !strings.HasPrefix(r.URL.Path, bookPath) && (s.machine == nil && !s.headless || !fromHomeOnMachine[r.URL.Path]) {
		answer(w, http.StatusForbidden, map[string]string{"error": "that only works on the computer the box runs on"})
		return
	}
	secure(w.Header())
	r.Body = http.MaxBytesReader(w, r.Body, limitFor(r.URL.Path))
	s.routes.ServeHTTP(w, s.withPerson(r))
}

type homeStatus struct {
	On       bool              `json:"on"`
	Browsers bool              `json:"browsers"`
	Devices  []homelink.Device `json:"devices"`
}

// homeStatus is only for whoever runs the box.
func (s *Server) homeStatus(ctx context.Context) *homeStatus {
	if s.elsewhere(ctx) || !s.runner(ctx) {
		return nil
	}
	on, devices := s.door.Status()
	return &homeStatus{On: on, Browsers: s.door.Browsers(), Devices: devices}
}

func (s *Server) runner(ctx context.Context) bool {
	me := signedIn(ctx)
	if _, err := s.house.Box(me); err != nil {
		return false
	}
	for _, p := range s.house.People() {
		if p.ID == me {
			return p.Runner
		}
	}
	return false
}

type homeRequest struct {
	On   bool   `json:"on"`
	ID   string `json:"id"`
	Code string `json:"code"`
	Mine bool   `json:"mine"` // a code for this person's own device
}

// athome adds the actions about other computers at home.
func (s *Server) athome(mux *http.ServeMux) {
	for path, do := range map[string]func(homeRequest) (string, error){
		"home-open":     func(in homeRequest) (string, error) { return "", s.door.Set(in.On) },
		"home-browsers": func(in homeRequest) (string, error) { return "", s.door.SetBrowsers(in.On) },
		"home-browser":  func(homeRequest) (string, error) { return s.door.BrowserCode() },
		"home-remove":   func(in homeRequest) (string, error) { return "", s.door.Remove(in.ID) },
	} {
		handle(mux, path, func(_ http.ResponseWriter, r *http.Request, in homeRequest) (entered, error) {
			if !s.runner(r.Context()) {
				return entered{}, errors.New("only the person who runs this box can do that")
			}
			code, err := do(in)
			return entered{Code: code}, err
		})
	}
	// Making a code also opens the door, so that nobody has to look for that.
	handle(mux, "home-code", func(_ http.ResponseWriter, r *http.Request, in homeRequest) (entered, error) {
		if !s.runner(r.Context()) {
			return entered{}, errors.New("only the person who runs this box can do that")
		}
		if open, _ := s.door.Status(); !open {
			if err := s.door.Set(true); err != nil {
				return entered{}, err
			}
		}
		owner := ""
		if in.Mine {
			owner = signedIn(r.Context())
		}
		code, err := s.door.Code(owner)
		return entered{Code: code}, err
	})
	// A device that just linked with its owner's code is signed in by the box.
	handle(mux, "greet", func(w http.ResponseWriter, r *http.Request, _ none) (none, error) {
		device, _ := homelink.From(r.Context())
		person, ok := s.door.Greet(device.ID)
		if !ok {
			return none{}, errors.New("sign in with your password")
		}
		if _, err := s.house.Box(person); err != nil {
			return none{}, err
		}
		s.remember(w, r, person)
		return none{}, nil
	})
	handle(mux, "link", func(_ http.ResponseWriter, r *http.Request, in homeRequest) (none, error) {
		// Someone who first set up a phone by itself can still link it. Their
		// account here stays as it is, and is back when they stop using the box.
		people := s.house.People()
		var mine *box.Box
		if len(people) > 0 {
			_, devices := s.door.Status()
			b, err := s.house.Box(signedIn(r.Context()))
			if err != nil || len(people) > 1 || len(devices) > 0 {
				return none{}, errors.New("this computer is a box itself")
			}
			mine = b
		}
		remote, err := homelink.Link(r.Context(), s.house.Root(), in.Code)
		if err != nil {
			return none{}, err
		}
		if mine != nil { // from now on, the files go to the other box
			plan := mine.Status().Plan
			plan.Folders = nil
			if err := mine.SetPlan(plan); err != nil {
				return none{}, errors.Join(err, remote.Forget())
			}
		}
		return none{}, s.use(remote)
	})
}
