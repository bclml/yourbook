//go:build attacktest

package tests

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/home"
	"github.com/bclml/yourbook/src/mesh"
	"github.com/bclml/yourbook/src/near"
	"github.com/bclml/yourbook/src/neighbour"
	"github.com/bclml/yourbook/src/talk"
	"golang.org/x/crypto/blake2b"
)

// street is two HopCell home radios with towers between them, as a box sees
// them. HopCell's own code is core/src/home.cpp and neighbour.cpp there.
type street struct {
	mu     sync.Mutex
	boxes  [2]net.Conn
	state  byte
	kinds  map[byte]int
	talked [][]byte
	code   string  // what each radio was given
	added  [2]bool // whether each radio has the other as a neighbour
	doors  [2]net.Listener
}

const streetCode = "7K2M4QXD9F3HT6WB"

func (s *street) say(c net.Conn, step byte, body []byte) {
	c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(body)+1)), append([]byte{step}, body...)...))
}

func (s *street) list(i int) []byte {
	name := []string{"Ana's radio", "Ben's radio"}[1-i]
	out := append([]byte{1}, bytes.Repeat([]byte{byte(i + 1)}, 16)...)
	if !s.added[i] {
		return out
	}
	out = append(out, bytes.Repeat([]byte{byte(2 - i)}, 16)...)
	return append(append(out, s.state, byte(len(name))), name...)
}

func (s *street) tell() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.boxes {
		if c != nil {
			s.say(c, 7, s.list(i))
		}
	}
}

func (s *street) serve(t *testing.T, i int) {
	for {
		c, err := s.doors[i].Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			read := func() (byte, []byte) {
				head := make([]byte, 2)
				if _, err := io.ReadFull(c, head); err != nil {
					return 0, nil
				}
				b := make([]byte, binary.BigEndian.Uint16(head))
				if _, err := io.ReadFull(c, b); err != nil {
					return 0, nil
				}
				return b[0], b[1:]
			}
			if step, b := read(); step != 6 || !bytes.Equal(b, []byte{1}) {
				return
			}
			challenge := []byte("sixteen letters!")
			s.say(c, 6, append([]byte{1}, challenge...))
			_, b := read()
			key := blake2b.Sum256([]byte("HopCell neighbour code\x00" + s.given()))
			sum := must(blake2b.New256(key[:]))
			sum.Write(append([]byte("HopCell box\x00"), challenge...))
			if !bytes.Equal(b, append([]byte{1}, sum.Sum(nil)...)) {
				s.say(c, 5, []byte{3})
				return
			}
			s.mu.Lock()
			s.boxes[i] = c
			s.mu.Unlock()
			s.tell()
			for {
				step, b := read()
				if step == 0 {
					return
				}
				if step == 9 && len(b) == 17 {
					s.mu.Lock()
					if !bytes.Equal(b[1:], bytes.Repeat([]byte{byte(2 - i)}, 16)) {
						t.Errorf("it added %x", b)
					}
					s.added[i] = b[0] == 1
					s.mu.Unlock()
					s.tell()
				}
				if step != 8 {
					continue
				}
				if len(b) < 17 || len(b) > 17+1336 {
					t.Errorf("a packet of %d", len(b))
				}
				s.mu.Lock()
				s.kinds[b[16]]++
				if s.talked = append(s.talked, b); len(s.talked) > 300 {
					s.talked = s.talked[100:]
				}
				if to := s.boxes[1-i]; to != nil && s.state == neighbour.Ready && s.added == [2]bool{true, true} {
					s.say(to, 8, append(bytes.Repeat([]byte{byte(i + 1)}, 16), b[16:]...))
				}
				s.mu.Unlock()
			}
		}()
	}
}

func (s *street) given() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

func newStreet(t *testing.T) *street {
	s := &street{kinds: map[byte]int{}, state: neighbour.Ready, code: streetCode, added: [2]bool{true, true}}
	for i := range s.doors {
		s.doors[i] = must(net.Listen("tcp", "127.0.0.1:0"))
		t.Cleanup(func() { s.doors[i].Close() })
		go s.serve(t, i)
	}
	return s
}

// neighbours are friends whose boxes lost each other when the internet went
// out. Only the radios join them. First comes what happens before they meet.
func neighbours(t *testing.T, first func([2]*neighbour.Link)) (boxes [2]*box.Box, links [2]*neighbour.Link) {
	homes, hubs := [2]home.Home{}, [2]*near.Hub{}
	start := func(i int, listen string, hub *near.Hub) *box.Box {
		return must(box.Start(homes[i], box.Options{Listen: listen, Every: 300 * time.Millisecond, Near: hub, Link: links[i]}))
	}
	for i, name := range []string{"ana", "ben"} {
		dir := t.TempDir()
		homes[i] = must(home.At(filepath.Join(dir, "home")))
		check(t, homes[i].Setup(name, filepath.Join(dir, "store"), "a long password"))
		hubs[i] = must(near.Open(netip.MustParseAddrPort(freePort(t)), nil))
		links[i] = must(neighbour.Open(filepath.Join(dir, "neighbours.json"), hubs[i], nil))
		boxes[i] = start(i, freePort(t), nil)
	}
	t.Cleanup(func() {
		for i := range boxes {
			boxes[i].Close()
			links[i].Close()
			hubs[i].Close()
		}
	})
	first(links)
	makeFriends(t, boxes[0], boxes[1])
	until(t, "them to meet", func() bool { return connection(boxes[0]) == "direct" && connection(boxes[1]) == "direct" })
	for i := range boxes {
		check(t, boxes[i].Close())
	}
	// Both run on this computer, and would soon leave the radios for that.
	at := [2]string{freePort(t), freePort(t)}
	mesh.KeepApart(at[0], at[1])
	for i := range boxes {
		boxes[i] = start(i, at[i], hubs[i])
	}
	return boxes, links
}

func connection(b *box.Box) string { return must(b.Friends())[0].Connection }

func overTheRadio(t *testing.T, boxes [2]*box.Box) {
	until(t, "them to meet over the radios", func() bool { return connection(boxes[0]) == "radio" && connection(boxes[1]) == "radio" })
	if !boxes[0].SlowLink() {
		t.Error("calls don't know that it is slow")
	}
	// Longer than one packet.
	long := strings.Repeat("The internet is out. ", 180)
	must(boxes[0].Talk().Send(talk.Chat, []talk.PersonID{boxID(boxes[1])}, "", long))
	until(t, "the message", func() bool {
		m := boxes[1].Talk().Messages(talk.Chat)
		return len(m) == 1 && m[0].Body == long
	})
	room := ""
	eventually(t, "ringing", func(_ ctx) (err error) { room, err = boxes[0].Voice().Ring(boxID(boxes[1])); return err })
	until(t, "the phone to ring", func() bool { return len(boxes[1].Voice().Ringing()) == 1 })
	check(t, boxes[0].EnterRoom("", room))
	check(t, boxes[1].EnterRoom("", boxes[1].Voice().Ringing()[0].Room))
	hears(t, boxes[1], "hello", func() { must(boxes[0].Visit()).Say([]byte("hello")) })
	hears(t, boxes[0], "hi", func() { must(boxes[1].Visit()).Say([]byte("hi")) })
}

// Messages and calls between neighbours, with nothing but HopCell radios.
func TestNeighboursOverHopCell(t *testing.T) {
	t.Parallel()
	s := newStreet(t)
	boxes, links := neighbours(t, func([2]*neighbour.Link) {})
	time.Sleep(2 * time.Second)
	if connection(boxes[0]) != "" {
		t.Fatal("they found each other anyway, so this test shows nothing")
	}
	for i, l := range links {
		check(t, l.Use("7k2m-4qxd-9f3h-t6wb", s.doors[i].Addr().String()))
	}
	until(t, "both radios", func() bool { return links[0].State().On && links[1].State().On })
	if st := links[0].State(); !st.Tower || len(st.People) != 1 || st.People[0] != (neighbour.Person{Name: "Ben's radio", State: neighbour.Ready}) {
		t.Fatalf("%+v", st)
	}
	s.tell()
	overTheRadio(t, boxes)
	until(t, "the call to go first", func() bool {
		must(boxes[0].Visit()).Say([]byte("still here"))
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.kinds[2] > 0
	})
	s.mu.Lock()
	if s.kinds[3] == 0 || len(s.kinds) != 2 {
		t.Errorf("calls and the rest: %v", s.kinds)
	}
	for _, b := range s.talked {
		if b[16] == 2 && len(b) > 17+4+500 {
			t.Error("something big went as a call")
		}
		if bytes.Contains(b, []byte("internet")) {
			t.Error("a radio can read a message")
		}
	}
	// A tower's owner turns it off: nothing more goes out.
	s.state = neighbour.TowerOff
	s.mu.Unlock()
	s.tell()
	until(t, "both to hear of it", func() bool {
		return links[0].State().People[0].State == neighbour.TowerOff && links[1].State().People[0].State == neighbour.TowerOff
	})
	count := func() int { s.mu.Lock(); defer s.mu.Unlock(); return s.kinds[2] + s.kinds[3] }
	time.Sleep(300 * time.Millisecond)
	before := count()
	time.Sleep(time.Second)
	if count() != before {
		t.Error("it still sends")
	}
}

// Nothing is typed: a phone scans the radio's code, and two friends who scan
// each other's get their radios linked too.
func TestNeighboursWithAScan(t *testing.T) {
	t.Parallel()
	s := newStreet(t)
	s.added = [2]bool{}
	var boxes [2]*box.Box
	var links [2]*neighbour.Link
	for i, name := range []string{"ana", "ben"} {
		dir := t.TempDir()
		hub := must(near.Open(netip.MustParseAddrPort(freePort(t)), nil))
		links[i] = must(neighbour.Open(filepath.Join(dir, "neighbours.json"), hub, nil))
		h := must(home.At(filepath.Join(dir, "home")))
		check(t, h.Setup(name, filepath.Join(dir, "store"), "a long password"))
		boxes[i] = must(box.Start(h, box.Options{Listen: freePort(t), Every: 300 * time.Millisecond, Near: hub, Link: links[i]}))
		t.Cleanup(func() { boxes[i].Close(); links[i].Close(); hub.Close() })
		// Each radio gets its code from the picture. It waits without a complaint.
		check(t, links[i].Use("0000000000000000", s.doors[i].Addr().String()))
		picture := must(links[i].Pair())
		if again := must(links[i].Pair()); again != picture {
			t.Error("the picture changed")
		}
		time.Sleep(300 * time.Millisecond)
		if st := links[i].State(); !st.Waiting || st.On || st.Problem != "" {
			t.Errorf("before the scan: %+v", st)
		}
		code, ok := strings.CutPrefix(picture, "hopcell://box/")
		if !ok || len(code) != 16 {
			t.Fatal(picture)
		}
		s.mu.Lock()
		s.code = code
		s.mu.Unlock()
		until(t, "the radio after the scan", func() bool { st := links[i].State(); return st.On && !st.Waiting })
	}
	has := func(a, b bool) func() bool {
		return func() bool { s.tell(); s.mu.Lock(); defer s.mu.Unlock(); return s.added == [2]bool{a, b} }
	}
	makeFriends(t, boxes[0], boxes[1])
	until(t, "both radios to have each other", has(true, true))
	until(t, "the links to show it", func() bool { return len(links[0].State().People) == 1 && len(links[1].State().People) == 1 })
	// Ben removes Ana in HopCell's app. The box respects that.
	s.mu.Lock()
	s.added[1] = false
	s.mu.Unlock()
	for range 5 {
		s.tell()
		time.Sleep(200 * time.Millisecond)
	}
	if !has(true, false)() {
		t.Error("the box added her again")
	}
	// Until they scan again.
	makeFriends(t, boxes[0], boxes[1])
	until(t, "both radios again", has(true, true))
	check(t, boxes[0].Remove(string(boxID(boxes[1]))))
	until(t, "Ana's radio to let go of Ben", has(false, true))
}

// What a neighbour's box sends reaches the boxes here, and nothing else.
func TestYourBookLinkLetsNobodyIn(t *testing.T) {
	t.Parallel()
	s := newStreet(t)
	hub := must(near.Open(netip.MustParseAddrPort(freePort(t)), nil))
	defer hub.Close()
	link := must(neighbour.Open(filepath.Join(t.TempDir(), "n.json"), hub, nil))
	defer link.Close()
	for code, address := range map[string]string{"": "", "short": "", "7K2M4QXD9F3HT6WU": "", streetCode: "8.8.8.8:5001", "7K2M4QXD9F3HT6W1": "example.com:5001"} {
		if (link.Use(code, address) == nil) != (code == "") {
			t.Errorf("%q %q", code, address)
		}
	}
	at := s.doors[0].Addr().String()
	check(t, link.Use("0000-0000-0000-0000", at))
	until(t, "the wrong code to show", func() bool { return strings.Contains(link.State().Problem, "code isn't right") })
	check(t, link.Use(streetCode, at))
	until(t, "the radio", func() bool { return link.State().On })

	listen := func() (*net.UDPConn, uint16) {
		c := must(net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}))
		t.Cleanup(func() { c.Close() })
		return c, uint16(c.LocalAddr().(*net.UDPAddr).Port)
	}
	mine, port := listen()
	helper, helping := listen()
	other, private := listen() // another program on this computer
	for _, w := range []near.Who{{ID: "ana", Port: port}, {ID: "dan", Port: helping, Helps: true}} {
		w.Friends, w.Found = func() []string { return nil }, func(string, netip.AddrPort, bool) {}
		defer hub.Join(w)()
	}
	send := func(from, to uint16, words string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		b := append(bytes.Repeat([]byte{2}, 16), 3)
		b = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(b, from), to)
		s.say(s.boxes[0], 8, append(b, words...))
	}
	hear := func(c *net.UDPConn) (string, netip.AddrPort) {
		buf := make([]byte, 100)
		c.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
		n, from, _ := c.ReadFromUDPAddrPort(buf)
		return string(buf[:n]), from
	}
	send(4747, private, "let me in")
	send(4747, helping, "to the internet, please")
	send(0, port, "from nowhere")
	send(4747, port, "hello")
	if got, _ := hear(other); got != "" {
		t.Errorf("another program got %q", got)
	}
	if got, _ := hear(helper); got != "" {
		t.Errorf("someone who passes things on to the internet got %q", got)
	}
	got, door := hear(mine)
	if got != "hello" || !door.Addr().IsLoopback() {
		t.Fatalf("%q from %v", got, door)
	}
	// The same door leads back. Another program can't use it.
	other.WriteToUDPAddrPort([]byte("from another program"), door)
	mine.WriteToUDPAddrPort([]byte("hello to you"), door)
	until(t, "the answer", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.talked = slices.DeleteFunc(s.talked, func(b []byte) bool { return bytes.Contains(b, []byte("ownbook near 1")) }) // looking for friends
		return len(s.talked) > 0
	})
	s.mu.Lock()
	for _, b := range s.talked {
		if string(b[21:]) != "hello to you" || binary.BigEndian.Uint16(b[17:]) != port || binary.BigEndian.Uint16(b[19:]) != 4747 {
			t.Errorf("%q", b)
		}
	}
	// A broken list, and a radio that hangs up.
	s.say(s.boxes[0], 7, []byte{1, 2, 3})
	s.say(s.boxes[0], 7, nil)
	s.say(s.boxes[0], 8, []byte{1})
	s.boxes[0].Close()
	s.mu.Unlock()
	until(t, "it to notice", func() bool { return !link.State().On && link.State().Problem != "" })
	check(t, link.Use("", ""))
	if st := link.State(); st.Set || st.Problem != "" {
		t.Errorf("%+v", st)
	}
}

// With HopCell's own program for the radios and the tower, if it is there:
// YOURBOOK_HOPCELL is address,code,address,code.
func TestNeighboursWithHopCellItself(t *testing.T) {
	where := strings.Split(os.Getenv("YOURBOOK_HOPCELL"), ",")
	if len(where) != 4 {
		t.Skip("needs HopCell's simulator")
	}
	both := func(links [2]*neighbour.Link) {
		until(t, "both radios", func() bool { return links[0].State().On && links[1].State().On })
	}
	scan := strings.HasPrefix(where[1], "@")
	// The radios come first. Then two friends scan each other, and that is all.
	boxes, links := neighbours(t, func(links [2]*neighbour.Link) {
		if !scan {
			return
		}
		for i, l := range links {
			check(t, l.Use("0000000000000000", where[2*i]))
			code := strings.TrimPrefix(must(l.Pair()), "hopcell://box/")
			check(t, os.WriteFile(where[2*i+1][1:], []byte(code), 0o600)) // in place of a phone that scans
		}
		both(links)
	})
	if !scan {
		for i, l := range links {
			check(t, l.Use(where[2*i+1], where[2*i]))
		}
		both(links)
	}
	overTheRadio(t, boxes)
}
