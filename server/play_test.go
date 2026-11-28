package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"trellis"

	"piano/internal/hub"
	"piano/internal/music"
)

type fakePieces map[string]hub.Piece

func (f fakePieces) Piece(id string) (hub.Piece, error) {
	p, ok := f[id]
	if !ok {
		return hub.Piece{}, errors.New("no such work " + id)
	}
	return p, nil
}

func (f fakePieces) Events(id string) ([]music.Event, []int, float64, error) {
	p, err := f.Piece(id)
	if err != nil {
		return nil, nil, 0, err
	}
	return []music.Event{{Kind: music.On, Time: 0, A: 60, B: 80, Staff: 1}, {Kind: music.Off, Time: 1, A: 60, Staff: 1}}, p.Hands, 1, nil
}

// site is a test server where the header X-Test-User says who is signed in (trellis is not under test).
func site(t *testing.T) (*Server, string) {
	t.Helper()
	pieces := fakePieces{
		"file-id-000001": {ID: "file-id-000001", Title: "Prelude", Composer: "Bach", Duration: 60},
		"score-elise":    {ID: "score-elise", Title: "Für Elise", Composer: "Beethoven", Duration: 100, Hands: []int{1, 2}, Sheet: true},
	}
	s := &Server{pieces: pieces}
	s.hub = hub.New(pieces.Piece, time.Now)
	s.commands = s.transport()
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := r.Header.Get("X-Test-User")
			if u == "" {
				u = r.URL.Query().Get("as")
				q := r.URL.Query()
				q.Del("as")
				r.URL.RawQuery = q.Encode()
			}
			if u == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(trellis.SetTestUserWithRole(r.Context(), u, trellis.RoleStandardUser)))
		})
	})
	s.routes(r)
	ts := httptest.NewServer(r)
	t.Cleanup(ts.Close)
	return s, ts.URL
}

func call(t *testing.T, base, user, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	req.Header.Set("X-Test-User", user)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	return res.StatusCode, m
}

// stream opens an event stream and returns a function giving its next event (pings skipped).
func stream(t *testing.T, base, user, path string) func() map[string]any {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", base+path, nil)
	req.Header.Set("X-Test-User", user)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("GET %s: %d %s", path, res.StatusCode, raw)
	}
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if data, found := strings.CutPrefix(sc.Text(), "data: "); found {
				lines <- data
			}
		}
		close(lines)
	}()
	return func() map[string]any {
		t.Helper()
		for {
			select {
			case l, open := <-lines:
				if !open {
					t.Fatal("the stream closed")
				}
				var m map[string]any
				_ = json.Unmarshal([]byte(l), &m)
				if m["cmd"] == "ping" || m["type"] == "ping" {
					continue
				}
				return m
			case <-time.After(3 * time.Second):
				t.Fatalf("nothing more on %s", path)
			}
		}
	}
}

func TestADeviceConnectsIsSentAPieceAndItsReportsReachThePage(t *testing.T) {
	_, base := site(t)
	if _, r := call(t, base, "anna", "GET", "/api/targets", ""); r["targets"].([]any)[0].(map[string]any)["ready"] != false {
		t.Fatalf("before the piano connects: %v", r)
	}
	cmds := stream(t, base, deviceUser, "/api/device/stream?device=grand&kind=grand&name=The+grand+piano")
	if c := cmds(); c["cmd"] != "hello" {
		t.Fatalf("%v", c)
	}
	page := stream(t, base, "anna", "/api/events?target=grand")
	if st := page(); st["ready"] != true || st["type"] != "state" {
		t.Fatalf("%v", st)
	}
	if code, r := call(t, base, "anna", "POST", "/api/play", `{"ids":["score-elise"],"hands":[2],"speed":0.5}`); code != 200 || r["ok"] != true {
		t.Fatalf("play: %d %v", code, r)
	}
	c := cmds()
	if c["cmd"] != "load" || c["events"] != "/api/pieces/score-elise/events" || c["speed"] != 0.5 {
		t.Fatalf("%v", c)
	}
	if st := page(); st["title"] != "Für Elise" || st["sheet"] != true {
		t.Fatalf("%v", st)
	}
	code, ev := call(t, base, deviceUser, "GET", "/api/pieces/score-elise/events", "")
	if code != 200 || len(ev["events"].([]any)) != 2 || len(ev["hands"].([]any)) != 2 || ev["duration"] != 1.0 {
		t.Fatalf("events: %d %v", code, ev)
	}
	code, r := call(t, base, deviceUser, "POST", "/api/device/report",
		`{"device":"grand","seq":1,"state":{"piece":"score-elise","playing":true,"pos":4,"duration":100,"transpose":0,"speed":0.5,"hands":[2],"volume":90,"ended":false,"error":null,"n":2}}`)
	if code != 200 || r["ok"] != true {
		t.Fatalf("report: %d %v", code, r)
	}
	if st := page(); st["playing"] != true || st["volume"] != 90.0 || st["playing_hands"].([]any)[0] != 2.0 {
		t.Fatalf("%v", st)
	}
	if code, _ := call(t, base, "anna", "POST", "/api/toggle", `{}`); code != 200 {
		t.Fatal("toggle")
	}
	if c := cmds(); c["cmd"] != "pause" {
		t.Fatalf("%v", c)
	}
}

func TestBadRequestsAreRefusedWithTheirReason(t *testing.T) {
	_, base := site(t)
	stream(t, base, deviceUser, "/api/device/stream?device=grand&kind=grand")()
	for _, c := range []struct {
		user, method, path, body, want string
		code                           int
	}{
		{"anna", "POST", "/api/play", `{"ids":["file-id-000001"],"shuffel":true}`, `unknown field "shuffel" (this takes all, hands, id, ids, shuffle, speed, target, transpose)`, 400},
		{"anna", "POST", "/api/play", `{"ids":["file-id-999999"]}`, "no such work", 400},
		{"anna", "POST", "/api/seek", `{}`, "t is required", 400},
		{"anna", "POST", "/api/volume", `{"v":500}`, "0 to 127", 400},
		{"anna", "POST", "/api/dance", `{}`, "unknown command", 404},
		{"anna", "POST", "/api/play", `{"ids":["file-id-000001"],"target":"tab-7"}`, "no such target", 400},
		{"anna", "GET", "/api/device/stream?device=grand&kind=grand", "", "only the piano itself", 403},
		{"anna", "GET", "/api/device/stream?device=tab-1&kind=organ", "", "not grand, speakers or midi", 400},
		{"anna", "GET", "/api/device/stream?device=tab-1&kind=speakers&colour=red", "", "unknown parameter", 400},
		{deviceUser, "POST", "/api/play", `{"ids":["file-id-000001"]}`, "the piano's token", 403},
		{deviceUser, "GET", "/api/targets", "", "the piano's token", 403},
		{appUser, "GET", "/api/targets", "", "handing over a performance", 403},
		{appUser, "GET", "/api/pieces/file-id-000001/events", "", "handing over a performance", 403},
		{appUser, "POST", "/api/play", `{"ids":["file-id-000001"]}`, "handing over a performance", 403},
		{appUser, "GET", "/api/device/stream?device=tab-1&kind=speakers", "", "handing over a performance", 403},
		{deviceUser, "GET", "/api/device/stream?device=tab-1&kind=speakers", "", "for the grand alone", 403},
		{deviceUser, "POST", "/api/device/report", `{"device":"grand","seq":1,"state":{"playing":true,"position":3}}`, `unknown field "position"`, 400},
		{deviceUser, "POST", "/api/device/report", `{"device":"grand"}`, "state are required", 400},
		{"anna", "GET", "/api/pieces/nothing/events", "", "no such work", 404},
		{"anna", "GET", "/api/events?target=tab-9", "", "no such target", 404},
	} {
		code, r := call(t, base, c.user, c.method, c.path, c.body)
		if code != c.code || r["ok"] != false || !strings.Contains(r["error"].(string), c.want) {
			t.Errorf("%s %s %s: %d %v, want %d %q", c.user, c.method, c.path, code, r, c.code, c.want)
		}
	}
}

func TestABrowserIsADeviceOfItsOwner(t *testing.T) {
	_, base := site(t)
	cmds := stream(t, base, "anna", "/api/device/stream?device=tab-1&kind=speakers&name=This+laptop")
	cmds()
	_, r := call(t, base, "anna", "GET", "/api/targets", "")
	if ts := r["targets"].([]any); len(ts) != 2 || ts[1].(map[string]any)["name"] != "This laptop" {
		t.Fatalf("%v", r)
	}
	if _, r := call(t, base, "ben", "GET", "/api/targets", ""); len(r["targets"].([]any)) != 1 {
		t.Fatalf("ben sees anna's laptop: %v", r)
	}
	if code, r := call(t, base, "anna", "POST", "/api/play", `{"target":"tab-1","id":"file-id-000001"}`); code != 200 {
		t.Fatalf("%v", r)
	}
	if c := cmds(); c["cmd"] != "load" || c["piece"] != "file-id-000001" {
		t.Fatalf("%v", c)
	}
	if code, _ := call(t, base, "ben", "POST", "/api/stop", `{"target":"tab-1"}`); code != 400 {
		t.Fatal("ben stopped anna's laptop")
	}
}
