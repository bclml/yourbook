//go:build attacktest

package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bclml/yourbook/src/box"
	"github.com/bclml/yourbook/src/home"
	"github.com/bclml/yourbook/src/house"
	"github.com/bclml/yourbook/src/identity"
	"github.com/bclml/yourbook/src/invite"
	"github.com/bclml/yourbook/src/mesh"
	"github.com/bclml/yourbook/src/share"
	"github.com/bclml/yourbook/src/talk"
	"github.com/bclml/yourbook/src/web"
)

func startBox(t *testing.T, h home.Home, listen string) *box.Box {
	t.Helper()
	b, err := box.Start(h, box.Options{Listen: listen, Every: 300 * time.Millisecond})
	check(t, err)
	return b
}

func newBox(t *testing.T, name string) (*box.Box, home.Home) {
	t.Helper()
	dir := t.TempDir()
	h := must(home.At(filepath.Join(dir, "home")))
	check(t, h.Setup(name, filepath.Join(dir, "store"), "a long password"))
	return startBox(t, h, freePort(t)), h
}

func boxID(b *box.Box) talk.PersonID { return talk.PersonID(must(b.Owner().Fingerprint())) }

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	eventually(t, what, func(context.Context) error {
		if !done() {
			return errors.New("not yet")
		}
		return nil
	})
}

// Two people with no server of any kind: swap codes, talk, and keep talking
// after one of them moves to a new internet address.
func TestFriendsWithoutAnyServer(t *testing.T) {
	t.Parallel()
	alice, _ := newBox(t, "alice")
	defer alice.Close()
	bob, bobHome := newBox(t, "bob")
	defer func() { bob.Close() }()

	code := must(alice.Invite(everything))
	reply := must(bob.Join(code[:40]+"\n "+code[40:], everything)) // wrapped by a chat app
	check(t, alice.Accept(reply))
	if alice.Accept(reply) == nil {
		t.Fatal("an invite worked twice")
	}
	if a, b := must(alice.Friends())[0], must(bob.Friends())[0]; a.Name != "bob" || a.SafetyNumber != b.SafetyNumber {
		t.Fatalf("%+v %+v", a, b)
	}
	must(alice.Talk().Publish("hello", nil, nil))
	must(bob.Talk().Send(talk.Chat, []talk.PersonID{boxID(alice)}, "", "hi"))
	until(t, "first contact", func() bool {
		return len(bob.Talk().Feed()) == 1 && len(alice.Talk().Messages(talk.Chat)) == 1
	})

	check(t, bob.Close())
	bob = startBox(t, bobHome, freePort(t)) // same box, new address
	must(alice.Talk().Send(talk.Chat, []talk.PersonID{boxID(bob)}, "", "still there?"))
	until(t, "contact after moving", func() bool { return len(bob.Talk().Messages(talk.Chat)) == 2 })
}

// Bob and Carol cannot connect directly. Helen, a friend of both, helps.
func TestFriendsBoxRelays(t *testing.T) {
	t.Parallel()
	start := func(name string, helper bool) (person, string) {
		id, listen := must(identity.New(name)), freePort(t)
		n, err := mesh.Start(mesh.Options{
			Identity: id, DeviceNumber: 1, Listen: listen, Helper: helper, RelayOnly: !helper, HideLocalAddresses: true,
		})
		check(t, err)
		t.Cleanup(func() { n.Close() })
		return person{id, n}, listen
	}
	helen, address := start("helen", true)
	bob, _ := start("bob", false)
	carol, _ := start("carol", false)
	for _, p := range []person{bob, carol} {
		befriend(t, helen, p, nil, nil)
		check(t, p.node.SetReach(helen.contact(), mesh.Reach{Endpoints: []string{address}, Helper: true}))
	}
	befriend(t, bob, carol, everything, everything)
	l := must(carol.node.Listen(share.Messages))
	go serveEcho(l, share.Messages)
	eventually(t, "relayed by a friend", func(context.Context) error {
		s, err := open(bob, carol.node.Address(), share.Messages, 3*time.Second)
		if err == nil {
			s.Close()
		}
		return err
	})
	if !bob.node.Relayed(carol.node.Address()) {
		t.Fatal("it did not go through Helen")
	}
}

func TestInviteCodesAreChecked(t *testing.T) {
	id := must(identity.New("alice"))
	card := invite.Card{Contact: must(id.Contact().PEM())}
	good := invite.New(card)
	text := must(good.Invite())
	old := good
	old.Expires = time.Now().Add(-time.Minute)
	for name, bad := range map[string]string{
		"empty": "", "cut short": text[:len(text)-20], "reply as invite": must(good.ReplyText()), "expired": must(old.Invite()),
	} {
		if _, _, err := invite.ParseInvite(bad); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
	if _, _, err := invite.ParseInvite(text); err != nil {
		t.Fatal(err)
	}
}

type browser struct {
	t    *testing.T
	base string
	http *http.Client
}

func (b browser) do(path string, in, out any) error {
	b.t.Helper()
	body := must(json.Marshal(in))
	res, err := b.http.Post(b.base+"/api/"+path, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data := must(io.ReadAll(res.Body))
	if res.StatusCode != 200 {
		return fmt.Errorf("%s: %s", res.Status, data)
	}
	if out == nil {
		// Setting up can work only in part, and then says so.
		if path == "setup" && bytes.Contains(data, []byte("could not start")) {
			return fmt.Errorf("%s", data)
		}
		return nil
	}
	return json.Unmarshal(data, out)
}

func (b browser) read(path string, out any) error {
	res, err := b.http.Get(b.base + "/api/" + path)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New(res.Status)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func TestOwnersPage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	s, err := web.New(must(house.Open(filepath.Join(dir, "home"), box.Options{Listen: freePort(t)})), l.Addr(), web.Options{})
	check(t, err)
	defer s.Close()
	server := httptest.NewUnstartedServer(s)
	server.Listener.Close()
	server.Listener = l
	server.Start()
	defer server.Close()

	// Without the link there is nothing to see.
	res := must(http.Get(server.URL + "/api/page"))
	if res.Body.Close(); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("anyone can open the page:", res.Status)
	}
	jar := must(cookiejar.New(nil))
	b := browser{t, server.URL, &http.Client{Jar: jar}}
	res = must(b.http.Get(s.URL()))
	if res.Body.Close(); res.StatusCode != 200 {
		t.Fatal(res.Status)
	}
	// Other websites cannot act through the signed-in browser.
	for header, value := range map[string]string{"Origin": "https://evil.example", "Host": "evil.example"} {
		req := must(http.NewRequest("POST", server.URL+"/api/post", strings.NewReader(`{"body":"x"}`)))
		if header == "Host" {
			req.Host = value
		} else {
			req.Header.Set(header, value)
		}
		req.AddCookie(jar.Cookies(req.URL)[0])
		res := must(http.DefaultClient.Do(req))
		if res.Body.Close(); res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: %s", header, res.Status)
		}
	}

	var made struct{ Warning string }
	check(t, b.do("setup", map[string]string{"name": "Alice", "store": filepath.Join(dir, "store"), "password": "correct horse"}, &made))
	if made.Warning != "" {
		t.Fatalf("%+v", made)
	}
	// The page's script expects lists, even when they are empty.
	res = must(b.http.Get(server.URL + "/api/page"))
	var fresh map[string]any
	check(t, json.NewDecoder(res.Body).Decode(&fresh))
	res.Body.Close()
	for _, list := range []string{"friends", "features", "feed", "chat", "mail"} {
		if fresh[list] == nil {
			t.Fatalf("%s is null on a new box", list)
		}
	}
	write(t, dir, "photos/cat.jpg", "fur")
	check(t, b.do("plan", map[string]any{
		"store": filepath.Join(dir, "store"), "second": filepath.Join(dir, "second"),
		"folders": []string{filepath.Join(dir, "photos")}, "hours": 0,
	}, nil))
	check(t, b.do("backup", struct{}{}, nil))
	var versions struct{ Versions []box.Version }
	until(t, "backup", func() bool {
		res := must(b.http.Get(server.URL + "/api/page"))
		defer res.Body.Close()
		var p struct{ Status box.Status }
		check(t, json.NewDecoder(res.Body).Decode(&p))
		last := p.Status.Last
		return !p.Status.Busy && last.Files == 1 && len(last.Problems) == 0 && !last.SecondCopy.IsZero()
	})
	res = must(b.http.Get(server.URL + "/api/versions"))
	check(t, json.NewDecoder(res.Body).Decode(&versions))
	res.Body.Close()
	check(t, b.do("restore", map[string]string{"id": versions.Versions[0].ID, "into": filepath.Join(dir, "back")}, nil))
	same(t, tree(t, filepath.Join(dir, "back")), map[string]string{"cat.jpg": "fur"})
}
