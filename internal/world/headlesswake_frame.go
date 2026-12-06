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
)

// streamEvent is the part of one stdout line a headless wake acts on.
type streamEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	RequestID string          `json:"request_id"`
	Request   *streamRequest  `json:"request"`
	Response  json.RawMessage `json:"response"`
}

// streamRequest is a control_request from the CLI: can_use_tool is a
// permission question.
type streamRequest struct {
	Subtype     string          `json:"subtype"`
	ToolName    string          `json:"tool_name"`
	Description string          `json:"description"`
	Input       json.RawMessage `json:"input"`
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

// controlErrorLine refuses a control_request aiagent does not handle, so the
// CLI is not left waiting for an answer.
func controlErrorLine(requestID, why string) []byte {
	return jsonLine(streamControlResponse{Type: "control_response",
		Response: streamControlReply{Subtype: "error", RequestID: requestID, Error: why}})
}

// interruptLine stops the turn in progress, as Esc does in a terminal.
func interruptLine(requestID string) []byte {
	return jsonLine(streamControlRequest{Type: "control_request", RequestID: requestID,
		Request: streamControlSubtype{Subtype: "interrupt"}})
}
