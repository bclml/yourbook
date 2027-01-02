// Package neighbour reaches the boxes of neighbours through HopCell radios,
// without the internet.
//
//	box --- Wi-Fi ---> home radio --- HaLow ---> tower(s) ---> their radio ---> their box
//
// It follows HopCell's rules for YourBook link (specification 5.16): the
// owner of each radio and tower decides, calls go before everything else, and
// nothing goes over LoRa or on to the internet. The radio is a HopCell home
// radio on the same Wi-Fi. A QR code links it to the box, see friends.go.
//
// The boxes' own network doesn't know about radios. It sends packets to
// addresses, so each box of a neighbour gets a door: an address on this
// computer that stands for it, see door.go. What comes to a door goes over the
// radio, and the other way around. The packets are locked already, and friends
// find out who is who with the calls of package near.
package neighbour

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bclml/yourbook/src/near"
	"github.com/bclml/yourbook/src/netinfo"
)

const (
	// Port is where HopCell home radios listen.
	Port = 5001

	tryAgain = 15 * time.Second
	letters  = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // what a code is made of
)

var (
	errNone   = errors.New("no HopCell radio answers on your network. In HopCell's app, turn on Home Wi-Fi for your radio")
	errCode   = errors.New("the code isn't right. In HopCell's app, look under Home Wi-Fi, Neighbours")
	errOff    = errors.New("the radio has this turned off. In HopCell's app, turn it on under Home Wi-Fi, Neighbours")
	errFull   = errors.New("the radio already has as many phones and boxes as it can serve")
	errOld    = errors.New("the radio's firmware is too old for this. Update it in HopCell's app")
	errTyped  = errors.New("a code has 16 letters and numbers, like 7K2M-4QXD-9F3H-T6WB")
	errPlace  = errors.New("type the radio's address at home, like 192.168.1.50")
	errNoNear = errors.New("this box only listens to this computer, so neighbours can't reach it")
)

// State of a neighbour, as the radio says it.
const (
	Silent = iota // they have to add you too, and their box has to be on
	Ready
	TowerOff   // its owner has to allow it
	TowerRests // an emergency, or a low battery
	Away
)

// Person is a neighbour that the radio's owner added. The name is from their
// radio, which isn't always what a friend here is called.
type Person struct {
	Name  string `json:"name"`
	State int    `json:"state"`
}

// State is how the link is, for the page.
type State struct {
	Set     bool     `json:"set"` // it has a code
	On      bool     `json:"on"`  // the radio answers
	Tower   bool     `json:"tower"`
	Waiting bool     `json:"waiting"` // for a phone to scan the code
	Problem string   `json:"problem,omitempty"`
	People  []Person `json:"people"`
}

type file struct {
	Code    string `json:"code"`
	Address string `json:"address,omitempty"` // only if it can't be found
	New     bool   `json:"new,omitempty"`     // made here, and no radio has it yet

	Radio string   `json:"radio,omitempty"` // the radio's own name
	Met   []string `json:"met,omitempty"`   // friends' radios that it has or had as neighbours
	Drop  []string `json:"drop,omitempty"`  // those it has to let go of
}

// Link is the box's connection to its HopCell radio.
type Link struct {
	path string
	hub  *near.Hub
	log  *slog.Logger
	stop context.CancelFunc
	work sync.WaitGroup

	calls, rest chan []byte // frames for the radio

	mu      sync.Mutex
	file    file
	state   State
	changed chan struct{} // closed when the settings change
	people  map[id]*person
	busy    map[uint16]busy
	closed  bool
	pairing time.Time // when the page last showed the code
}

// Open reads the settings, and keeps connecting to the radio if there is one.
// Without a hub, which finds friends nearby, it stays off.
func Open(path string, hub *near.Hub, log *slog.Logger) (*Link, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	l := &Link{
		path: path, hub: hub, log: log, changed: make(chan struct{}), people: map[id]*person{}, busy: map[uint16]busy{},
		calls: make(chan []byte, 32), rest: make(chan []byte, 128),
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &l.file)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	l.stop = stop
	if hub != nil {
		leave := hub.Over(l.callOut)
		l.work.Go(func() {
			defer leave()
			l.connect(ctx)
		})
	}
	return l, nil
}

// Close lets go of the radio and closes every door.
func (l *Link) Close() error {
	l.stop()
	l.mu.Lock()
	l.closed = true // no new doors
	for _, p := range l.people {
		p.close()
	}
	l.mu.Unlock()
	l.work.Wait()
	return nil
}

// State describes the link. It never holds the code.
func (l *Link) State() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.state
	out.Set, out.Waiting = l.file.Code != "", l.file.New
	out.People = []Person{}
	if out.On {
		for _, p := range l.people {
			if p.listed {
				out.People = append(out.People, Person{p.name, p.state})
			}
		}
		slices.SortFunc(out.People, func(a, b Person) int { return strings.Compare(a.Name, b.Name) })
	}
	return out
}

// Use connects to the radio with this code, or lets go of it without one. The
// address is only needed if the radio can't be found.
func (l *Link) Use(code, address string) error {
	code = strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToUpper(code))
	address = strings.TrimSpace(address)
	if code == "" {
		address = ""
	} else if l.hub == nil {
		return errNoNear
	} else if len(code) != 16 || strings.Trim(code, letters) != "" {
		return errTyped
	}
	if address != "" {
		if _, _, err := net.SplitHostPort(address); err != nil {
			address = net.JoinHostPort(strings.Trim(address, "[]"), "5001")
		}
		// Only at home: the box must not be sent to other people's computers.
		if at, err := netip.ParseAddrPort(address); err != nil || !netinfo.Private(at.Addr().Unmap()) {
			return errPlace
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.start(file{Code: code, Address: address})
}

// connect stays with the radio, and comes back after it was away.
func (l *Link) connect(ctx context.Context) {
	for ctx.Err() == nil {
		l.mu.Lock()
		f, changed := l.file, l.changed
		l.mu.Unlock()
		var again <-chan time.Time
		if f.Code != "" {
			one, cancel := context.WithCancel(ctx)
			go func() {
				select {
				case <-changed:
					cancel()
				case <-one.Done():
				}
			}()
			err := l.visit(one, f)
			cancel()
			l.mu.Lock()
			if l.changed == changed { // or the page already shows something newer
				l.state = State{}
				// Until someone has scanned the code, no radio knows it.
				if err != nil && !(l.file.New && (errors.Is(err, errCode) || errors.Is(err, errOff))) {
					l.state.Problem = err.Error()
				}
			}
			wait := tryAgain
			if l.file.New && time.Since(l.pairing) < pairingFor {
				wait = pairEvery
			}
			l.mu.Unlock()
			again = time.After(wait)
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-again:
		}
	}
}

// visit looks for the radio, and stays as long as it can.
func (l *Link) visit(ctx context.Context, f file) error {
	places := []string{f.Address}
	if f.Address == "" {
		if places = find(ctx); len(places) == 0 {
			return errNone
		}
	}
	// A home can have more than one radio. The code says which one it is.
	var problem error
	for _, at := range places {
		err := l.talk(ctx, at, f.Code)
		if ctx.Err() != nil {
			return nil
		}
		if problem == nil || errors.Is(problem, errCode) || errors.Is(problem, errOff) {
			problem = err
		}
	}
	return problem
}

// find asks every home network for HopCell radios.
func find(ctx context.Context) []string {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil
	}
	defer conn.Close()
	out := []string{}
	buf := make([]byte, 200)
	for range 3 { // a question can get lost
		for _, at := range netinfo.Everyone(Port) {
			conn.WriteToUDPAddrPort([]byte("HopCell home?"), at)
		}
		conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
		for ctx.Err() == nil && len(out) < 8 {
			n, from, err := conn.ReadFromUDPAddrPort(buf)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				time.Sleep(20 * time.Millisecond) // Windows reports other people's closed ports here
				continue
			}
			at := netip.AddrPortFrom(from.Addr().Unmap(), Port)
			if strings.HasPrefix(string(buf[:n]), "HopCell home|") && netinfo.Private(at.Addr()) && !slices.Contains(out, at.String()) {
				out = append(out, at.String())
			}
		}
		if len(out) > 0 {
			break
		}
	}
	return out
}

// id is how HopCell names a radio.
type id [16]byte

func (i id) String() string { return hex.EncodeToString(i[:4]) }
