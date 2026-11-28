package zeus

import (
	"encoding/json"
	"errors"
)

// ChatRequest is one question for /ai/v1/chat. With a Schema the answer is a JSON document to it.
type ChatRequest struct {
	Prompt      string
	System      string
	Schema      any      // a JSON schema; nil for plain text
	Temperature *float64 // nil: Zeus's own
}

// Chat asks Zeus's chat one question and returns the text of the answer (which model answers is
// Zeus's choice). The errors are Do's; a 2xx that is not Zeus's answer is an *Outage as well.
func (c *Client) Chat(req ChatRequest, priority string) (string, error) {
	if req.Prompt == "" {
		return "", errors.New("zeus: a chat needs a prompt")
	}
	body := map[string]any{"prompt": req.Prompt}
	if req.System != "" {
		body["system"] = req.System
	}
	if req.Schema != nil {
		body["json"], body["schema"] = true, req.Schema
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", errors.New("zeus: the schema can't be sent: " + err.Error())
	}
	_, got, err := c.Do("POST", "/ai/v1/chat", raw, "application/json", priority)
	if err != nil {
		return "", err
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(got, &out); err != nil {
		return "", &Outage{Message: "Zeus's answer wasn't the JSON a chat answers with"}
	}
	return out.Text, nil
}
