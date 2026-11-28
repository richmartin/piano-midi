package zeus

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL, Token: "t0ken"}
}

func TestARequestCarriesTheTokenAndHowUrgentItIs(t *testing.T) {
	var got *http.Request
	var sent string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		w.WriteHeader(202)
		io.WriteString(w, `{"job":"perform-1"}`)
	})
	status, body, err := c.Do("POST", "/ai/v1/perform", []byte(`{"a":1}`), "application/json", "deferred")
	if err != nil || status != 202 || string(body) != `{"job":"perform-1"}` {
		t.Fatalf("got %d %q %v", status, body, err)
	}
	if got.Header.Get("Authorization") != "Bearer t0ken" || got.Header.Get("X-Zeus-Priority") != "deferred" ||
		got.Header.Get("Content-Type") != "application/json" || sent != `{"a":1}` || got.URL.Path != "/ai/v1/perform" {
		t.Fatalf("request was %v %q", got.Header, sent)
	}
	if _, _, err := c.Do("GET", "/ai/v1/perform/jobs/x", nil, "", "batch"); err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("Content-Type") != "" || got.Header.Get("X-Zeus-Priority") != "batch" {
		t.Fatalf("a request with no body: %v", got.Header)
	}
}

func TestAnAnswerIsAJobGoneAnOutageOrARefusal(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gone":
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"no such job","code":"job_not_found"}`)
		case "/missing":
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"no such page"}`)
		case "/down":
			w.WriteHeader(503)
			io.WriteString(w, `<html>restarting</html>`)
		case "/refused":
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"unknown field \"tempo\""}`)
		case "/silent":
			w.WriteHeader(403)
		}
	})
	var gone *JobGone
	var out *Outage
	var no *Refused
	if _, _, err := c.Do("GET", "/gone", nil, "", "deferred"); !errors.As(err, &gone) || gone.Path != "/gone" {
		t.Fatalf("a forgotten job: %v", err)
	}
	if _, _, err := c.Do("GET", "/missing", nil, "", "deferred"); !errors.As(err, &no) || no.Status != 404 ||
		err.Error() != "Zeus: no such page (404)" {
		t.Fatalf("another 404 is a refusal: %v", err)
	}
	if _, _, err := c.Do("GET", "/down", nil, "", "deferred"); !errors.As(err, &out) ||
		err.Error() != "Zeus: <html>restarting</html> (503)" {
		t.Fatalf("a 5xx is an outage: %v", err)
	}
	if _, _, err := c.Do("GET", "/refused", nil, "", "deferred"); !errors.As(err, &no) || errors.As(err, &out) ||
		!strings.Contains(err.Error(), `unknown field "tempo" (400)`) {
		t.Fatalf("a 400 is a refusal: %v", err)
	}
	if _, _, err := c.Do("GET", "/silent", nil, "", "deferred"); err == nil || err.Error() != "Zeus: Forbidden (403)" {
		t.Fatalf("a refusal with no words: %v", err)
	}
}

func TestZeusOutOfReachIsAnOutage(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	c := &Client{URL: srv.URL, Token: "t"}
	srv.Close()
	var out *Outage
	if _, _, err := c.Do("GET", "/x", nil, "", "deferred"); !errors.As(err, &out) || !strings.HasPrefix(err.Error(), "can't reach Zeus: ") {
		t.Fatalf("got %v", err)
	}
}

func TestEveryRequestMustSayHowUrgentItIs(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { t.Error("Zeus was asked") })
	for _, p := range []string{"", "urgent"} {
		if _, _, err := c.Do("GET", "/x", nil, "", p); err == nil || !strings.Contains(err.Error(), "priority") {
			t.Fatalf("priority %q: %v", p, err)
		}
	}
}

func TestReadyNeedsBothTheAddressAndTheToken(t *testing.T) {
	var none *Client
	if none.Ready() || (&Client{URL: "http://zeus"}).Ready() || (&Client{Token: "t"}).Ready() || !(&Client{URL: "http://zeus", Token: "t"}).Ready() {
		t.Fatal("Ready is wrong")
	}
}

func TestChatAsksForJSONToASchemaAndGivesBackTheText(t *testing.T) {
	var sent map[string]any
	var got *http.Request
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got, sent = r, nil
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"text":"{\"a\":1}","model":"some-model"}`)
	})
	temp := 0.4
	text, err := c.Chat(ChatRequest{Prompt: "the prompt", System: "the system", Schema: map[string]any{"type": "object"},
		Temperature: &temp}, Interactive)
	if err != nil || text != `{"a":1}` {
		t.Fatalf("got %q %v", text, err)
	}
	if got.Method != "POST" || got.URL.Path != "/ai/v1/chat" || got.Header.Get("X-Zeus-Priority") != "interactive" ||
		got.Header.Get("Content-Type") != "application/json" || got.Header.Get("Authorization") != "Bearer t0ken" {
		t.Fatalf("request was %s %s %v", got.Method, got.URL.Path, got.Header)
	}
	want := map[string]any{"prompt": "the prompt", "system": "the system", "json": true,
		"schema": map[string]any{"type": "object"}, "temperature": 0.4}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("sent %v", sent)
	}
	// plain text: nothing is sent that wasn't asked for (Zeus refuses fields it doesn't know, and
	// an empty schema would be one to answer to)
	if _, err := c.Chat(ChatRequest{Prompt: "hello"}, Batch); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, map[string]any{"prompt": "hello"}) || got.Header.Get("X-Zeus-Priority") != "batch" {
		t.Fatalf("sent %v", sent)
	}
}

func TestChatSortsABadAnswer(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Prompt string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Prompt {
		case "refused":
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"prompt is required"}`)
		case "down":
			w.WriteHeader(503)
		case "html":
			io.WriteString(w, `<html>restarting</html>`)
		}
	})
	var refused *Refused
	if _, err := c.Chat(ChatRequest{Prompt: "refused"}, Interactive); !errors.As(err, &refused) || refused.Status != 400 {
		t.Fatalf("a 4xx: %v", err)
	}
	var out *Outage
	if _, err := c.Chat(ChatRequest{Prompt: "down"}, Interactive); !errors.As(err, &out) || out.Status != 503 {
		t.Fatalf("a 5xx: %v", err)
	}
	// a 200 that is not Zeus's answer (a proxy's page) is Zeus not answering
	if _, err := c.Chat(ChatRequest{Prompt: "html"}, Interactive); !errors.As(err, &out) || out.Status != 0 {
		t.Fatalf("not JSON: %v", err)
	}
	if _, err := c.Chat(ChatRequest{Prompt: ""}, Interactive); err == nil || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("no prompt: %v", err)
	}
	if _, err := c.Chat(ChatRequest{Prompt: "x"}, "soon"); err == nil {
		t.Fatal("a priority Zeus doesn't know was sent")
	}
}
