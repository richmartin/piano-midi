// Package bars is the server's side of correcting a misread bar.
//
// The editing itself (the bar grammar both ways, splicing one measure's bytes into the score) is
// Saxy's `barpencil`, a Go program built from the saxy repo (image/build-barpencil.sh) and
// installed beside the server: one implementation, shared by the two apps, owned and tested
// there. The server only asks it.
//
//	stdin   {"op": "measure", musicxml, part, n}             -> {part, number, meter, staves[], musicxml, loses?[]}
//	        {"op": "preview", musicxml, part, n, staves[]}   -> the same shape, for the bar as typed
//	        {"op": "rewrite", musicxml, part, n, staves[]}   -> {musicxml, bar: {that shape}}
//	exit 0 done; 1 refused, with {"error": {"code", "message"}} on stdout; anything else is a fault.
//	codes: bad_bar (the typing: the message is for the person, shown as it is), bad_ref (no such
//	part or bar), bar_unwritable (a length the grammar has no word for), bad_score.
package bars

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Bin is the command that runs barpencil: BARPENCIL from the environment (a path, or a command
// and its arguments), else `barpencil` wherever PATH has it (/usr/local/bin in the container).
var Bin = binFrom(os.Getenv("BARPENCIL"))

// Timeout is how long barpencil may take over one bar. It answers in milliseconds.
var Timeout = 20 * time.Second

func binFrom(env string) []string {
	if words := strings.Fields(env); len(words) > 0 {
		return words
	}
	return []string{"barpencil"}
}

// Error is barpencil refusing: Code says which kind, Message is its own words, for the person.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return e.Message }

// Fault is the bar editor itself not working (not installed, too slow, a request it can't take):
// ours to fix, not something the person typed.
type Fault struct{ Message string }

func (e *Fault) Error() string { return e.Message }

// Installed is true when there is a barpencil to ask.
func Installed() bool {
	_, err := exec.LookPath(Bin[0])
	return err == nil
}

// Ask sends barpencil one request (op and its fields) and returns its answer.
func Ask(op string, fields map[string]any) (map[string]any, error) {
	req := map[string]any{"op": op}
	for k, v := range fields {
		req[k] = v
	}
	in, err := json.Marshal(req)
	if err != nil {
		return nil, &Fault{"the bar editor can't be asked that: " + err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, Bin[0], Bin[1:]...)
	cmd.WaitDelay = time.Second // (a child of its own still holding the pipes doesn't hold us)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, &Fault{"the bar editor took too long"}
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return nil, &Fault{"the bar editor isn't installed here (no barpencil)"}
	case err != nil && !errors.As(err, &exit):
		return nil, &Fault{"the bar editor failed: " + err.Error()}
	}
	code := cmd.ProcessState.ExitCode()
	var out map[string]any
	if json.Unmarshal(stdout.Bytes(), &out) != nil {
		out = nil
	}
	if refused, ok := out["error"].(map[string]any); ok && code == 1 {
		return nil, &Error{Code: word(refused["code"]), Message: word(refused["message"])}
	}
	if code != 0 || out == nil {
		said := strings.TrimSpace(strings.ToValidUTF8(stderr.String(), "�"))
		if r := []rune(said); len(r) > 200 {
			said = string(r[:200])
		}
		if said == "" {
			said = fmt.Sprintf("exit %d", code)
		}
		return nil, &Fault{"the bar editor failed: " + said}
	}
	return out, nil
}

// word is one word of a refusal, "refused" when barpencil left it out.
func word(v any) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return "refused"
}

// ErrorCode is the kind of refusal, for a caller that shows it beside the words.
func (e *Error) ErrorCode() string { return e.Code }
