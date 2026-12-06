package world

import (
	"encoding/json"
	"strings"
	"testing"
)

// Lines captured from Claude Code 2.1.325 run as
// `claude -p --resume <id> --input-format stream-json --output-format stream-json
// --verbose --permission-prompt-tool stdio` (2026-12-06, throwaway session).
const (
	capturedCanUseTool = `{"type":"control_request","request_id":"0fe8f41d-b9b2-416c-ad45-7854c5b64316","request":{"subtype":"can_use_tool","tool_name":"Bash","display_name":"Bash","input":{"command":"echo hello > out.txt","description":"Write hello into out.txt in current directory"},"description":"Write hello into out.txt in current directory","permission_suggestions":[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"echo hello *"}],"behavior":"allow","destination":"localSettings"}]}}`
	capturedResult     = `{"type":"result","subtype":"success","is_error":false,"duration_api_ms":4538,"stop_reason":"end_turn","session_id":"3536e346-726e-4436-8c97-369293f4366e","total_cost_usd":0.0074}`
	capturedInit       = `{"type":"system","subtype":"init","session_id":"3536e346-726e-4436-8c97-369293f4366e"}`
)

func TestStreamUserLineIsOneJSONLineWithTheText(t *testing.T) {
	line := streamUserLine("สวัสดี\n\"quoted\" second line")
	if !strings.HasSuffix(string(line), "\n") || strings.Count(string(line), "\n") != 1 {
		t.Fatalf("want exactly one trailing newline, got %q", line)
	}
	var got struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatal(err)
	}
	if got.Type != "user" || got.Message.Role != "user" || got.Message.Content != "สวัสดี\n\"quoted\" second line" {
		t.Fatalf("got %+v", got)
	}
}

func TestParseStreamLineReadsAPermissionRequest(t *testing.T) {
	ev, err := parseStreamLine([]byte(capturedCanUseTool))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != "control_request" || ev.RequestID != "0fe8f41d-b9b2-416c-ad45-7854c5b64316" {
		t.Fatalf("got %+v", ev)
	}
	if ev.Request == nil || ev.Request.Subtype != "can_use_tool" || ev.Request.ToolName != "Bash" ||
		ev.Request.Description != "Write hello into out.txt in current directory" {
		t.Fatalf("request %+v", ev.Request)
	}
	if !strings.Contains(string(ev.Request.Input), `"echo hello > out.txt"`) {
		t.Fatalf("input %s", ev.Request.Input)
	}
}

func TestParseStreamLineReadsResultAndInit(t *testing.T) {
	ev, err := parseStreamLine([]byte(capturedResult))
	if err != nil || ev.Type != "result" || ev.SessionID != "3536e346-726e-4436-8c97-369293f4366e" {
		t.Fatalf("result: %+v %v", ev, err)
	}
	ev, err = parseStreamLine([]byte(capturedInit))
	if err != nil || ev.Type != "system" || ev.Subtype != "init" {
		t.Fatalf("init: %+v %v", ev, err)
	}
	if _, err := parseStreamLine([]byte("not json")); err == nil {
		t.Fatal("garbage must be an error")
	}
}

func TestPermissionReplyAllowEchoesTheInput(t *testing.T) {
	line := permissionReplyLine("req-1", true, json.RawMessage(`{"command":"ls"}`))
	want := `{"type":"control_response","response":{"subtype":"success","request_id":"req-1","response":{"behavior":"allow","updatedInput":{"command":"ls"}}}}` + "\n"
	if string(line) != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
}

func TestPermissionReplyDenyCarriesAMessage(t *testing.T) {
	line := permissionReplyLine("req-2", false, nil)
	want := `{"type":"control_response","response":{"subtype":"success","request_id":"req-2","response":{"behavior":"deny","message":"The owner said no from the aiagent web or app."}}}` + "\n"
	if string(line) != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
}

func TestUnsupportedControlRequestGetsAnErrorReply(t *testing.T) {
	line := controlErrorLine("req-3", "not supported by aiagent")
	want := `{"type":"control_response","response":{"subtype":"error","request_id":"req-3","error":"not supported by aiagent"}}` + "\n"
	if string(line) != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
}

func TestInterruptLine(t *testing.T) {
	line := interruptLine("int-1")
	want := `{"type":"control_request","request_id":"int-1","request":{"subtype":"interrupt"}}` + "\n"
	if string(line) != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
}
