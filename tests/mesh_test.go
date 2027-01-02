//go:build attacktest

// Package tests holds end-to-end tests that run real encrypted nodes.
package tests

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/identity"
	"github.com/bclml/yourbook/src/mesh"
	"github.com/bclml/yourbook/src/share"
)

const (
	reachable = 15 * time.Second
	blocked   = 3 * time.Second
)

var everything = share.Switches{share.Feed: true, share.Photos: true, share.Messages: true}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Systems hand out ports above 32768 to any program at any moment, so tests
// take theirs from below that, each one only once.
var nextPort atomic.Int32

// Parts of the suite run at the same time. Each holds the first port of a block,
// and uses the others in it, so that no two ever take the same one.
var held net.PacketConn // or Go closes it

func init() {
	for _, block := range rand.Perm(10) {
		first := 12000 + 2000*block
		if c, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", first)); err == nil {
			held = c
			nextPort.Store(int32(first))
			return
		}
	}
	panic("no free block of ports")
}

// tenPorts reserves them in one go, and gives the first.
func tenPorts() string { return fmt.Sprintf("127.0.0.1:%d", nextPort.Add(10)-9) }

func freePort(t *testing.T) string {
	t.Helper()
	for range 100 {
		address := fmt.Sprintf("127.0.0.1:%d", nextPort.Add(1))
		if c, err := net.ListenPacket("udp", address); err == nil {
			c.Close()
			return address
		}
	}
	t.Fatal("no free port")
	return ""
}

type person struct {
	id   *identity.Identity
	node *mesh.Node
}

func (p person) contact() identity.Contact { return p.id.Contact() }

type world struct {
	t      *testing.T
	server person
	via    *mesh.Rendezvous
	direct bool
}

func newWorld(t *testing.T, direct bool) *world {
	t.Helper()
	w := &world{t: t, direct: direct}
	endpoint := freePort(t)
	id := must(identity.New("rendezvous"))
	node, err := mesh.Start(mesh.Options{Identity: id, DeviceNumber: 1, Listen: endpoint, Helper: true})
	check(t, err)
	t.Cleanup(func() { node.Close() })
	w.server = person{id, node}
	w.via = &mesh.Rendezvous{Contact: id.Contact(), Endpoint: endpoint}
	return w
}

// join starts a person's box, echoing on every feature port.
func (w *world) join(id *identity.Identity, device *identity.Device) person {
	w.t.Helper()
	p := w.box(id, device)
	for _, f := range share.All() {
		l, err := p.node.Listen(f)
		check(w.t, err)
		go serveEcho(l, f)
	}
	return p
}

// box starts a person's box with nothing listening.
func (w *world) box(id *identity.Identity, device *identity.Device) person {
	w.t.Helper()
	check(w.t, w.server.node.SetFriend(id.Contact(), nil)) // enrol with the rendezvous
	listen := freePort(w.t)
	opts := mesh.Options{
		Identity: id, DeviceNumber: 1, Device: device, Listen: listen,
		Via: w.via, HideLocalAddresses: true, RelayOnly: !w.direct,
	}
	if w.direct {
		opts.Advertise = []string{listen}
	}
	node, err := mesh.Start(opts)
	check(w.t, err)
	w.t.Cleanup(func() { node.Close() })
	return person{id, node}
}

func serveEcho(l net.Listener, f share.Feature) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			fmt.Fprintf(c, "%s\n", f)
			io.Copy(c, c)
		}()
	}
}

type session struct {
	net.Conn
	r *bufio.Reader
}

func open(from person, to netip.Addr, f share.Feature, wait time.Duration) (*session, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	c, err := from.node.Dial(ctx, to, f)
	if err != nil {
		return nil, err
	}
	s := &session{c, bufio.NewReader(c)}
	c.SetDeadline(time.Now().Add(wait))
	if got, err := s.r.ReadString('\n'); err != nil || got != string(f)+"\n" {
		c.Close()
		return nil, fmt.Errorf("greeting %q: %v", got, err)
	}
	return s, nil
}

func (s *session) ping(wait time.Duration) error {
	s.SetDeadline(time.Now().Add(wait))
	if _, err := io.WriteString(s, "ping\n"); err != nil {
		return err
	}
	_, err := s.r.ReadString('\n')
	return err
}

func expectOpen(t *testing.T, from person, to netip.Addr, f share.Feature) *session {
	t.Helper()
	s, err := open(from, to, f, reachable)
	if err != nil {
		t.Fatalf("%s should be reachable: %v", f, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func expectBlocked(t *testing.T, from person, to netip.Addr, f share.Feature) {
	t.Helper()
	if s, err := open(from, to, f, blocked); err == nil {
		s.Close()
		t.Fatalf("%s should be blocked", f)
	}
}

func befriend(t *testing.T, a, b person, aGives, bGives share.Switches) {
	t.Helper()
	check(t, a.node.SetFriend(b.contact(), aGives))
	check(t, b.node.SetFriend(a.contact(), bGives))
}

// The make-or-break test: separate signing authorities, live per-feature
// switches, both directly and when all traffic has to go through the relay.
func TestSwitchesApplyLive(t *testing.T) {
	for name, direct := range map[string]bool{"direct": true, "relayed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, direct)
			alice := w.join(must(identity.New("alice")), nil)
			bob := w.join(must(identity.New("bob")), nil)
			befriend(t, alice, bob, share.Switches{share.Feed: true, share.Messages: true}, nil)
			home := alice.node.Address()

			feed := expectOpen(t, bob, home, share.Feed)
			messages := expectOpen(t, bob, home, share.Messages)
			expectBlocked(t, bob, home, share.Photos) // never switched on
			if got := alice.node.Relayed(bob.node.Address()); got == direct {
				t.Fatalf("relayed = %v, want %v", got, !direct)
			}

			start := time.Now()
			check(t, alice.node.SetFriend(bob.contact(), share.Switches{share.Feed: true}))
			t.Logf("switch applied in %v", time.Since(start))
			if messages.ping(blocked) == nil {
				t.Fatal("an open messages connection survived the switch")
			}
			expectBlocked(t, bob, home, share.Messages)
			check(t, feed.ping(reachable)) // same connection, undisturbed

			check(t, alice.node.SetFriend(bob.contact(), everything))
			expectOpen(t, bob, home, share.Messages)
			expectOpen(t, bob, home, share.Photos)

			check(t, alice.node.RemoveFriend(bob.contact()))
			if feed.ping(blocked) == nil {
				t.Fatal("a removed friend kept an open connection")
			}
			expectBlocked(t, bob, home, share.Feed)
		})
	}
}

func TestStrangerIsBlocked(t *testing.T) {
	t.Parallel()
	w := newWorld(t, true)
	alice := w.join(must(identity.New("alice")), nil)
	mallory := w.join(must(identity.New("mallory")), nil)
	check(t, mallory.node.SetFriend(alice.contact(), everything))
	for _, f := range share.All() {
		expectBlocked(t, mallory, alice.node.Address(), f)
	}
}

// Mallory is a real but barely trusted friend who signs themself a certificate
// for Carol's address, hoping to get Carol's access or receive Carol's messages.
func TestFriendCannotImpersonateAnother(t *testing.T) {
	t.Parallel()
	w := newWorld(t, true)
	carol := must(identity.New("carol"))
	malloryID := must(identity.New("mallory"))
	forged := must(malloryID.ForgeDevice(carol.Contact().DeviceAddress(1)))

	alice := w.join(must(identity.New("alice")), nil)
	mallory := w.join(malloryID, &forged)
	check(t, alice.node.SetFriend(carol.Contact(), everything))
	befriend(t, alice, mallory, nil, everything)
	check(t, mallory.node.SetFriend(carol.Contact(), everything))

	for _, f := range share.All() {
		expectBlocked(t, mallory, alice.node.Address(), f)
	}
	expectBlocked(t, alice, carol.Contact().DeviceAddress(1), share.Messages)
}
