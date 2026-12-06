// internal/world/headlesswake_frame.go
//
// The stream-json lines a headless wake (headlesswake.go) writes to and reads
// from `claude -p --input-format stream-json --output-format stream-json
// --permission-prompt-tool stdio`. One JSON object per line, both ways.
// Shapes measured on Claude Code 2.1.325 (docs/maintainers/0001-session-wake-design.md).
package world

import (
	"bytes"
	"encoding/json"
	"strings"
)

// streamEvent is the part of one stdout line a headless wake acts on.
type streamEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	RequestID string          `json:"request_id"`
	Request   *streamRequest  `json:"request"`
	Response  json.RawMessage `json:"response"`
	// Model and PermissionMode: the init line names both, a status line the
	// mode after a change.
	Model          string `json:"model"`
	PermissionMode string `json:"permissionMode"`
}

// controlReply is the CLI's answer to a control_request aiagent sent, nil on
// any other line.
func (ev streamEvent) controlReply() *streamControlReply {
	if ev.Type != "control_response" || len(ev.Response) == 0 {
		return nil
	}
	var r streamControlReply
	if json.Unmarshal(ev.Response, &r) != nil || r.RequestID == "" {
		return nil
	}
	return &r
}

// streamRequest is a control_request from the CLI: can_use_tool is a
// permission question.
type streamRequest struct {
	Subtype     string          `json:"subtype"`
	ToolName    string          `json:"tool_name"`
	Description string          `json:"description"`
	Input       json.RawMessage `json:"input"`
	ToolUseID   string          `json:"tool_use_id"`
}

func parseStreamLine(b []byte) (streamEvent, error) {
	var ev streamEvent
	err := json.Unmarshal(b, &ev)
	return ev, err
}

// jsonLine encodes v as one line, without HTML escaping, so text and tool
// input reach the CLI as they were written.
func jsonLine(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // only structs of strings and RawMessage: cannot fail
	return buf.Bytes()
}

type streamUserMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type streamUser struct {
	Type    string            `json:"type"`
	Message streamUserMessage `json:"message"`
}

// streamUserLine is a message the owner sent, as a user turn.
func streamUserLine(text string) []byte {
	return jsonLine(streamUser{Type: "user", Message: streamUserMessage{Role: "user", Content: text}})
}

// streamImage is a picture sent with a message, base64 encoded.
type streamImage struct {
	MediaType string
	Data      string
}

type streamImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type streamBlock struct {
	Type   string             `json:"type"`
	Text   string             `json:"text,omitempty"`
	Source *streamImageSource `json:"source,omitempty"`
}

type streamUserBlocks struct {
	Type    string `json:"type"`
	Message struct {
		Role    string        `json:"role"`
		Content []streamBlock `json:"content"`
	} `json:"message"`
}

// streamUserContentLine is a message with the pictures it names attached, as
// a terminal attaches a pasted picture. Without pictures it is streamUserLine.
func streamUserContentLine(text string, pics []streamImage) []byte {
	if len(pics) == 0 {
		return streamUserLine(text)
	}
	var u streamUserBlocks
	u.Type, u.Message.Role = "user", "user"
	u.Message.Content = append(u.Message.Content, streamBlock{Type: "text", Text: text})
	for _, p := range pics {
		u.Message.Content = append(u.Message.Content, streamBlock{Type: "image",
			Source: &streamImageSource{Type: "base64", MediaType: p.MediaType, Data: p.Data}})
	}
	return jsonLine(u)
}

const denyMessage = "The owner said no from the aiagent web or app."

type streamVerdict struct {
	Behavior     string          `json:"behavior"`
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
	Message      string          `json:"message,omitempty"`
}

type streamControlReply struct {
	Subtype   string         `json:"subtype"`
	RequestID string         `json:"request_id"`
	Response  *streamVerdict `json:"response,omitempty"`
	Error     string         `json:"error,omitempty"`
}

type streamControlResponse struct {
	Type     string             `json:"type"`
	Response streamControlReply `json:"response"`
}

type streamControlSubtype struct {
	Subtype string `json:"subtype"`
	Model   string `json:"model,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

type streamControlRequest struct {
	Type      string               `json:"type"`
	RequestID string               `json:"request_id"`
	Request   streamControlSubtype `json:"request"`
}

// permissionReplyLine answers a can_use_tool request. Allow echoes the tool's
// input unchanged: aiagent never edits what the agent asked to run.
func permissionReplyLine(requestID string, allow bool, input json.RawMessage) []byte {
	v := &streamVerdict{Behavior: "deny", Message: denyMessage}
	if allow {
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		v = &streamVerdict{Behavior: "allow", UpdatedInput: input}
	}
	return jsonLine(streamControlResponse{Type: "control_response",
		Response: streamControlReply{Subtype: "success", RequestID: requestID, Response: v}})
}

// permissionDenyLine refuses a can_use_tool request with the agent's reason.
func permissionDenyLine(requestID, message string) []byte {
	return jsonLine(streamControlResponse{Type: "control_response",
		Response: streamControlReply{Subtype: "success", RequestID: requestID,
			Response: &streamVerdict{Behavior: "deny", Message: message}}})
}

// controlErrorLine refuses a control_request aiagent does not handle, so the
// CLI is not left waiting for an answer.
func controlErrorLine(requestID, why string) []byte {
	return jsonLine(streamControlResponse{Type: "control_response",
		Response: streamControlReply{Subtype: "error", RequestID: requestID, Error: why}})
}

func controlLine(requestID string, req streamControlSubtype) []byte {
	return jsonLine(streamControlRequest{Type: "control_request", RequestID: requestID, Request: req})
}

// setModelLine switches the session's model, as /model does in a terminal.
func setModelLine(requestID, model string) []byte {
	return controlLine(requestID, streamControlSubtype{Subtype: "set_model", Model: model})
}

// setModeLine switches the permission mode, as Shift+Tab does in a terminal.
func setModeLine(requestID, mode string) []byte {
	return controlLine(requestID, streamControlSubtype{Subtype: "set_permission_mode", Mode: mode})
}

// askAnswerInput is the AskUserQuestion tool input with the owner's answers
// added under "answers", keyed by each question's own text, several picks and
// typed text joined by ", " (the shape Claude Code 2.1.325 takes from an SDK
// host, measured). The request must answer every question, name the
// questions' headers in order and pick only labels the question offers.
func askAnswerInput(input json.RawMessage, req AskRequest) (json.RawMessage, error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, ErrConflict("คำถามของ agent อ่านไม่ได้")
	}
	var qs []struct {
		Question string `json:"question"`
		Header   string `json:"header"`
		Options  []struct {
			Label string `json:"label"`
		} `json:"options"`
	}
	if err := json.Unmarshal(in["questions"], &qs); err != nil || len(qs) == 0 {
		return nil, ErrConflict("คำถามของ agent อ่านไม่ได้")
	}
	if len(req.Tabs) != len(qs) {
		return nil, ErrConflict("คำถามเปลี่ยนไปแล้ว โหลดหน้าใหม่แล้วตอบอีกครั้ง")
	}
	for i, q := range qs {
		if !sameText(truncateRunes(Redact(strings.TrimSpace(q.Header)), 100), req.Tabs[i]) {
			return nil, ErrConflict("คำถามเปลี่ยนไปแล้ว โหลดหน้าใหม่แล้วตอบอีกครั้ง")
		}
	}
	answers := map[string]string{}
	for _, a := range req.Answers {
		q := qs[a.Tab]
		var parts []string
		for _, o := range a.Options {
			ok := false
			for _, qo := range q.Options {
				ok = ok || o == truncateRunes(Redact(qo.Label), 200) || o == qo.Label
				if ok {
					o = qo.Label
					break
				}
			}
			if !ok {
				return nil, ErrBadRequest("ตัวเลือก \"" + o + "\" ไม่มีในคำถามนี้")
			}
			parts = append(parts, o)
		}
		if a.Text != "" {
			parts = append(parts, a.Text)
		}
		answers[q.Question] = strings.Join(parts, ", ")
	}
	for i, q := range qs {
		if _, ok := answers[q.Question]; !ok {
			return nil, ErrBadRequest("คำถาม \"" + req.Tabs[i] + "\" ยังไม่ได้เลือกคำตอบ")
		}
	}
	b, _ := json.Marshal(answers)
	in["answers"] = b
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(in)
	return json.RawMessage(bytes.TrimSpace(buf.Bytes())), nil
}

// interruptLine stops the turn in progress, as Esc does in a terminal.
func interruptLine(requestID string) []byte {
	return jsonLine(streamControlRequest{Type: "control_request", RequestID: requestID,
		Request: streamControlSubtype{Subtype: "interrupt"}})
}
