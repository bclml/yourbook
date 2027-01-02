//go:build attacktest

package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bclml/yourbook/src/ask"
	"github.com/bclml/yourbook/src/smart"
)

// What a model answers is only ever used as a pointer into lists, and the
// person reads what will really happen.
func TestThinkingIsChecked(t *testing.T) {
	t.Parallel()
	w := ask.World{
		Things:  []smart.Thing{{ID: "lamp", Name: "Kitchen light", Dims: true}, {ID: "secret", Name: "Alarm", Hidden: true}, {ID: "heat", Name: "Heater"}},
		Scenes:  []smart.Scene{{Name: "Movie", Do: []smart.Do{{ID: "lamp"}}}},
		Friends: []ask.Friend{{ID: "ben", Name: "Ben"}},
	}
	think := func(answer string, talk bool) (ask.Answer, error) {
		return ask.Think(t.Context(), func(_ context.Context, _, question string) (string, error) {
			if strings.Contains(question, "Alarm") || strings.Contains(question, "ben") || !strings.Contains(question, "Heater") {
				t.Error(question)
			}
			return answer, nil
		}, "It is cold and dark", w, talk)
	}
	a, err := think(`{"switch":[{"n":1,"on":true,"bright":"40"},{"n":2,"on":false},{"n":2,"on":true},{"n":3,"on":true},{"n":-1,"on":true}],"say":"Nothing will happen"}`, true)
	if check(t, err); fmt.Sprint(a.Do) != "[{lamp true 40} {heat false 0}]" || a.Say != "Turn on Kitchen light (40%), and turn off Heater?" {
		t.Errorf("%+v", a)
	}
	if a, _ = think(`{"scene":1}`, true); len(a.Do) != 1 || !strings.Contains(a.Say, "Movie") {
		t.Errorf("%+v", a)
	}
	if a, _ = think(`{"write":1,"text":"On my way"}`, true); a.Write != "ben" || a.Text != "On my way" {
		t.Errorf("%+v", a)
	}
	if a, _ = think(`{"say":"Wear a sweater."}`, true); a.Say != "Wear a sweater." || !a.Guess {
		t.Errorf("%+v", a)
	}
	for _, bad := range []string{"", "no", "[]", "{}", "null", `{"call":"ben"}`, `{"call":2}`, `{"scene":1e99}`, `{"switch":[{"n":9,"on":true}]}`, `{"switch":{}}`} {
		if a, err := think(bad, true); err == nil {
			t.Errorf("%s gave %+v", bad, a)
		}
	}
	if a, err := think(`{"say":"Made up."}`, false); err == nil {
		t.Errorf("a young person got %+v", a)
	}
}

// Ask turns to the model when its rules don't understand, and only then.
func TestAskThinks(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	var answer atomic.Value
	answer.Store(`{"say":"About 30 centimetres."}`)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			io.WriteString(w, `{"models":[{"name":"small"}]}`)
			return
		}
		asked.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": answer.Load().(string)}})
	}))
	defer model.Close()
	dir := t.TempDir()
	c := startComputer(t, filepath.Join(dir, "main"), freePort(t))
	check(t, c.do("setup", map[string]string{"name": "Ana", "store": filepath.Join(dir, "ana"), "password": "ana's password"}, nil))
	say := func(words string) (a ask.Answer) {
		t.Helper()
		check(t, c.do("ask", map[string]string{"words": words}, &a))
		return a
	}
	if a := say("How long is one foot in centimetres"); a.Guess || a.Find == "" {
		t.Errorf("without a model: %+v", a)
	}
	check(t, c.do("think-set", map[string]any{"on": true, "address": model.URL}, nil))
	if a := say("How long is one foot in centimetres"); a.Say != "About 30 centimetres." || !a.Guess || a.Find != "" {
		t.Errorf("%+v", a)
	}
	// The rules know these, so nobody waits for a model.
	before := asked.Load()
	if a := say("open my photos"); a.Room != "library" {
		t.Errorf("%+v", a)
	}
	if a := say("call 604 555 0100"); a.Dial != "6045550100" || asked.Load() != before {
		t.Errorf("%+v, asked %d", a, asked.Load()-before)
	}
	// A question about something else never switches or calls anything.
	w := ask.World{Things: []smart.Thing{{ID: "lamp", Name: "Kitchen light"}}}
	for words, sees := range map[string]bool{"What is the capital of France?": false, "Où est Paris ?": false, "How about the kitchen?": true, "It is dark": true} {
		a, err := ask.Think(t.Context(), func(_ context.Context, _, question string) (string, error) {
			if strings.Contains(question, "Kitchen light") != sees {
				t.Errorf("%q: the model got %s", words, question)
			}
			return `{"switch":[{"n":1,"on":true}],"find":"France","say":"Paris."}`, nil
		}, words, w, true)
		if err != nil || (len(a.Do) > 0) != sees || !sees && a.Say != "Paris." {
			t.Errorf("%q: %+v %v", words, a, err)
		}
	}
	// Nonsense, or a model that is gone, leaves what the rules made of it.
	answer.Store("I would love to help!")
	if a := say("How long is one foot in centimetres"); a.Guess || a.Find == "" {
		t.Errorf("%+v", a)
	}
	model.Close()
	if a := say("How long is one foot in centimetres"); a.Guess || a.Find == "" {
		t.Errorf("%+v", a)
	}
}
