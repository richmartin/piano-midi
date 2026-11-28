package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"trellis"
)

// deviceUser is who pianod is to the rest of the server once its bearer token has been accepted:
// it may hold the grand's stream, report for it and fetch pieces, and nothing else.
const deviceUser = "device:grand"

// appUser is another fleet app that hands the piano finished performances (Saxy's "Keep on the
// piano"): its token is good for score_add and nothing else.
const appUser = "app:handoff"

// httpError is a refusal with its own status (anything else a handler returns is a 400: the
// caller's mistake, in words they can read).
type httpError struct {
	status int
	msg    string
	code   string
}

func (e *httpError) Error() string { return e.msg }

func notFound(format string, a ...any) error {
	return &httpError{status: http.StatusNotFound, msg: fmt.Sprintf(format, a...)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ok answers a command that worked: {"ok": true} with the reply's own fields beside it.
func ok(w http.ResponseWriter, reply any) {
	if reply == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	b, err := json.Marshal(reply)
	if err != nil || len(b) < 2 || b[0] != '{' {
		fail(w, fmt.Errorf("the reply could not be written: %v", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if string(b) == "{}" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	_, _ = w.Write(append([]byte(`{"ok":true,`), b[1:]...))
}

// coded is an error that carries a machine-readable kind as well as its words (barpencil's refusals).
type coded interface{ ErrorCode() string }

// fail answers a command that did not: never a 2xx, always the reason.
func fail(w http.ResponseWriter, err error) {
	status, body := http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}
	var he *httpError
	if errors.As(err, &he) {
		status = he.status
		if he.code != "" {
			body["code"] = he.code
		}
	}
	var c coded
	if errors.As(err, &c) && c.ErrorCode() != "" {
		body["code"] = c.ErrorCode()
	}
	writeJSON(w, status, body)
}

// decodeStrict reads a JSON object into v, refusing fields v does not have: a misspelt field would
// otherwise look exactly like success (fleet rule: APIs fail loudly).
func decodeStrict(r *http.Request, v any, limit int64) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return fmt.Errorf("the request could not be read: %v", err)
	}
	if int64(len(body)) > limit {
		return &httpError{status: http.StatusRequestEntityTooLarge, msg: "the request is too large"}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if name, found := strings.CutPrefix(err.Error(), "json: unknown field "); found {
			return fmt.Errorf("unknown field %s (this takes %s)", name, strings.Join(fieldsOf(v), ", "))
		}
		return fmt.Errorf("the request is not the JSON expected: %v", err)
	}
	if dec.More() {
		return errors.New("unexpected data after the JSON object")
	}
	return nil
}

// userID is who is asking ("" if nobody: the middleware has already refused those).
func userID(r *http.Request) string {
	if u := trellis.UserFromContext(r.Context()); u != nil {
		return u.ID
	}
	return ""
}

// sse starts a server-sent event stream and returns how to write one event to it.
func sse(w http.ResponseWriter) (func(data []byte) bool, bool) {
	fl, can := w.(http.Flusher)
	if !can {
		return nil, false
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	return func(data []byte) bool {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return false
		}
		fl.Flush()
		return true
	}, true
}
