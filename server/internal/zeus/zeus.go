// Package zeus is the one door to the fleet's AI services: plain HTTP to Zeus's /ai/v1/* with the
// app's bearer token. Nothing here knows what a capability is for; it sends a request, says how
// urgent it is (Zeus schedules the GPUs on that), and sorts a bad answer into the three kinds a
// caller treats differently:
//
//   - *JobGone: Zeus no longer has the job (it expired, or the backend restarted). Send the work again.
//   - *Outage:  Zeus can't be reached, or answered 5xx. Worth waiting out.
//   - *Refused: Zeus said no (4xx). Waiting won't help; the words are Zeus's own.
package zeus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Timeout is how long one request may take when the Client has no HTTP client of its own.
const Timeout = 120 * time.Second

// The urgencies Zeus schedules on: someone is watching a spinner; someone asked and will come back;
// nobody is waiting.
const (
	Interactive = "interactive"
	Deferred    = "deferred"
	Batch       = "batch"
)

var fallback = &http.Client{Timeout: Timeout}

// Client is where Zeus is and who is asking. HTTP may be nil (a client with Timeout is used).
type Client struct {
	URL, Token string
	HTTP       *http.Client
}

// JobGone: Zeus answered 404 job_not_found for Path.
type JobGone struct{ Path string }

func (e *JobGone) Error() string { return "Zeus no longer has the job at " + e.Path }

// Outage: Zeus is out of reach or answered 5xx (Status is 0 when it never answered).
type Outage struct {
	Status  int
	Message string
}

func (e *Outage) Error() string { return e.Message }

// Refused: Zeus answered 4xx, in its own words.
type Refused struct {
	Status  int
	Message string
}

func (e *Refused) Error() string { return e.Message }

// Ready is true when both the address and the token are set.
func (c *Client) Ready() bool { return c != nil && c.URL != "" && c.Token != "" }

// Do sends one request and returns the status and body of a 2xx answer. body may be nil (then no
// Content-Type is sent). priority is required: a request that doesn't say how urgent it is would
// be scheduled as if someone were watching it.
func (c *Client) Do(method, path string, body []byte, ctype, priority string) (int, []byte, error) {
	if priority != Interactive && priority != Deferred && priority != Batch {
		return 0, nil, fmt.Errorf("zeus: priority is %s, %s or %s, not %q", Interactive, Deferred, Batch, priority)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, strings.TrimRight(c.URL, "/")+path, rd)
	if err != nil {
		return 0, nil, fmt.Errorf("zeus: %w", err)
	}
	req.Header.Set("User-Agent", "piano")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("X-Zeus-Priority", priority)
	if body != nil {
		req.Header.Set("Content-Type", ctype)
	}
	hc := c.HTTP
	if hc == nil {
		hc = fallback
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, &Outage{Message: "can't reach Zeus: " + err.Error()}
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil { // the connection dropped part way through the answer
		return 0, nil, &Outage{Status: resp.StatusCode, Message: "can't reach Zeus: " + err.Error()}
	}
	if resp.StatusCode < 400 {
		return resp.StatusCode, got, nil
	}
	said, code := problem(got)
	if resp.StatusCode == 404 && code == "job_not_found" {
		return resp.StatusCode, nil, &JobGone{Path: path}
	}
	if said == "" {
		said = http.StatusText(resp.StatusCode)
	}
	msg := fmt.Sprintf("Zeus: %s (%d)", said, resp.StatusCode)
	if resp.StatusCode >= 500 {
		return resp.StatusCode, nil, &Outage{Status: resp.StatusCode, Message: msg}
	}
	return resp.StatusCode, nil, &Refused{Status: resp.StatusCode, Message: msg}
}

// problem reads an error answer: Zeus's own are {"error": words, "code"?: which}; anything else (a
// proxy's HTML page while Zeus restarts) is shown as it came, cut short.
func problem(body []byte) (said, code string) {
	var e struct {
		Error any    `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(body, &e) != nil {
		return strings.ToValidUTF8(string(body[:min(len(body), 200)]), "�"), ""
	}
	switch v := e.Error.(type) {
	case nil:
	case string:
		said = v
	default:
		b, _ := json.Marshal(v)
		said = string(b)
	}
	return said, e.Code
}
