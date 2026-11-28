// Package barstest is a stand-in for Saxy's `barpencil` CLI for tests, to the contract agreed with
// the Saxy agent (2026-11-28): strict JSON on stdin, JSON on stdout; exit 0 done, 1 refused
// ({error:{code,message}}), 2 misuse. Its "score" is tiny:
// <measure number="N">text of staff 1|text of staff 2</measure>. Only the contract is real; the
// grammar is Saxy's and is tested there.
//
// There is no separate program to build: the test binary itself plays barpencil when it is run
// with FAKE_BARPENCIL=1, which Fake arranges.
package barstest

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

const env = "FAKE_BARPENCIL"

// Fake is called first thing in a package's TestMain. In the test run it returns the command
// that runs the stand-in (for bars.Bin); in the process that command starts, it answers the one
// request on stdin and exits.
func Fake() []string {
	if os.Getenv(env) == "1" {
		os.Exit(answer())
	}
	os.Setenv(env, "1")
	return []string{os.Args[0]}
}

var fields = map[string][]string{
	"measure": {"op", "musicxml", "part", "n"},
	"rewrite": {"op", "musicxml", "part", "n", "staves"},
	"preview": {"op", "musicxml", "part", "n", "staves"},
}

func refuse(code, message string) int {
	json.NewEncoder(os.Stdout).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
	return 1
}

func answer() int {
	var req struct {
		Op       string   `json:"op"`
		MusicXML string   `json:"musicxml"`
		Part     string   `json:"part"`
		N        string   `json:"n"`
		Staves   []string `json:"staves"`
	}
	var all map[string]json.RawMessage
	dec := json.NewDecoder(os.Stdin)
	if err := dec.Decode(&all); err != nil {
		fmt.Fprintln(os.Stderr, "barpencil:", err)
		return 2
	}
	var op string
	json.Unmarshal(all["op"], &op)
	known, ok := fields[op]
	if !ok {
		fmt.Fprintf(os.Stderr, "barpencil: no such op %q\n", op)
		return 2
	}
	var extra []string
	for k := range all {
		if !strings.Contains(" "+strings.Join(known, " ")+" ", " "+k+" ") {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return refuse("bad_request", fmt.Sprintf("unknown field %q", extra[0]))
	}
	whole, _ := json.Marshal(all)
	if err := json.Unmarshal(whole, &req); err != nil { // strict: n is text, staves a list of text
		fmt.Fprintln(os.Stderr, "barpencil:", err)
		return 2
	}
	if !strings.Contains(req.MusicXML, "<score-partwise") {
		return refuse("bad_score", "line 1: not a score")
	}
	m := regexp.MustCompile(`(?s)<measure number="` + regexp.QuoteMeta(req.N) + `">(.*?)</measure>`).FindStringSubmatchIndex(req.MusicXML)
	if req.Part != "P1" || m == nil {
		return refuse("bad_ref", fmt.Sprintf("no bar %s in part %s", req.N, req.Part))
	}
	bar := req.MusicXML[m[2]:m[3]]
	shape := func(staves []string) map[string]any {
		out := map[string]any{"part": "P1", "number": req.N, "meter": "4/4", "staves": staves,
			"musicxml": "<score-partwise><one-bar>" + strings.Join(staves, "|") + "</one-bar></score-partwise>"}
		if strings.Contains(bar, "voice2") {
			out["loses"] = []map[string]any{{"what": "voice", "staff": 1, "count": 1}, {"what": "slurs"}}
		}
		return out
	}
	if strings.Contains(bar, "triplet") {
		return refuse("bar_unwritable", "this bar has a length the grammar has no word for")
	}
	if req.Op == "measure" {
		json.NewEncoder(os.Stdout).Encode(shape(strings.Split(strings.ReplaceAll(bar, "voice2", ""), "|")))
		return 0
	}
	bad := len(req.Staves) != 2
	for _, s := range req.Staves {
		bad = bad || !(strings.Contains(s, "/q") || strings.Contains(s, "/w") || strings.Contains(s, "/h"))
	}
	if bad {
		return refuse("bad_bar", "staff 1 adds up to 2 beats of 4")
	}
	if req.Op == "preview" {
		json.NewEncoder(os.Stdout).Encode(shape(req.Staves))
		return 0
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"musicxml": req.MusicXML[:m[2]] + strings.Join(req.Staves, "|") + req.MusicXML[m[3]:], "bar": shape(req.Staves)})
	return 0
}
