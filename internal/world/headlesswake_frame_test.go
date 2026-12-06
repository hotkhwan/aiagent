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

// More lines captured from Claude Code 2.1.325 (2026-12-06, throwaway sessions
// in /tmp/hw-p1, model haiku).
const (
	capturedSetModelOK   = `{"type":"control_response","response":{"subtype":"success","request_id":"m1","response":{"model":"claude-sonnet-5-5"}}}`
	capturedSetModeError = `{"type":"control_response","response":{"subtype":"error","request_id":"c2","error":"Cannot set permission mode: must be one of acceptEdits, auto, bypassPermissions, default, dontAsk, plan","error_code":"invalid_mode"}}`
	capturedStatusMode   = `{"type":"system","subtype":"status","status":null,"permissionMode":"acceptEdits","uuid":"60cc44dd-b693-4354-a399-0f1f2fec4420","session_id":"ebee9504-7c43-4a4f-8c55-142683d803f4"}`
	capturedInitFull     = `{"type":"system","subtype":"init","session_id":"ebee9504-7c43-4a4f-8c55-142683d803f4","model":"claude-haiku-5-5","permissionMode":"auto"}`
	capturedAsk          = `{"type":"control_request","request_id":"f840285a-fccb-4f89-92ff-a049e5ddeb3d","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","display_name":"AskUserQuestion","input":{"questions":[{"question":"คุณชอบสีอะไรมากกว่ากัน?","header":"Color","options":[{"label":"Red","description":"สีแดง"},{"label":"Blue","description":"สีน้ำเงิน"}],"multiSelect":false},{"question":"คุณต้องการขนาดอะไร? (เลือกได้มากกว่า 1)","header":"Size","options":[{"label":"S","description":"ขนาด S"},{"label":"L","description":"ขนาด L"}],"multiSelect":true}]},"tool_use_id":"toolu_01M24uMf5ViDNrp4cm2hRTZV","requires_user_interaction":true}}`
)

func TestParseStreamLineReadsControlResponses(t *testing.T) {
	ev, _ := parseStreamLine([]byte(capturedSetModelOK))
	if r := ev.controlReply(); r == nil || r.RequestID != "m1" || r.Subtype != "success" {
		t.Fatalf("ok reply %+v", r)
	}
	ev, _ = parseStreamLine([]byte(capturedSetModeError))
	if r := ev.controlReply(); r == nil || r.RequestID != "c2" || r.Subtype != "error" || !strings.Contains(r.Error, "Cannot set permission mode") {
		t.Fatalf("error reply %+v", r)
	}
}

func TestParseStreamLineReadsModelAndMode(t *testing.T) {
	ev, _ := parseStreamLine([]byte(capturedStatusMode))
	if ev.PermissionMode != "acceptEdits" {
		t.Fatalf("status %+v", ev)
	}
	ev, _ = parseStreamLine([]byte(capturedInitFull))
	if ev.Model != "claude-haiku-5-5" || ev.PermissionMode != "auto" {
		t.Fatalf("init %+v", ev)
	}
}

func TestStreamUserContentLineCarriesPictures(t *testing.T) {
	line := streamUserContentLine("รูปแนบ 1: /s/uploads/a.png", []streamImage{{MediaType: "image/png", Data: "QUJD"}})
	want := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"รูปแนบ 1: /s/uploads/a.png"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUJD"}}]}}` + "\n"
	if string(line) != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
	if got := string(streamUserContentLine("hi", nil)); got != string(streamUserLine("hi")) {
		t.Fatalf("no pictures is a plain text turn: %s", got)
	}
}

func TestControlLines(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{string(setModelLine("a1", "sonnet")), `{"type":"control_request","request_id":"a1","request":{"subtype":"set_model","model":"sonnet"}}`},
		{string(setModeLine("a2", "auto")), `{"type":"control_request","request_id":"a2","request":{"subtype":"set_permission_mode","mode":"auto"}}`},
		{string(permissionDenyLine("a3", "chat instead")), `{"type":"control_response","response":{"subtype":"success","request_id":"a3","response":{"behavior":"deny","message":"chat instead"}}}`},
	} {
		if tc.got != tc.want+"\n" {
			t.Fatalf("got  %s\nwant %s", tc.got, tc.want)
		}
	}
}

func TestAskAnswerInputAddsAnswersByQuestion(t *testing.T) {
	ev, _ := parseStreamLine([]byte(capturedAsk))
	in, err := askAnswerInput(ev.Request.Input, AskRequest{
		Tabs: []string{"Color", "Size"},
		Answers: []AskAnswer{
			{Tab: 0, Question: "คุณชอบสีอะไรมากกว่ากัน?", Options: []string{"Blue"}},
			{Tab: 1, Question: "x", Options: []string{"S", "L"}, Text: "ไซส์ M ถ้ามี"},
		},
		Submit: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Questions []json.RawMessage  `json:"questions"`
		Answers   map[string]string `json:"answers"`
	}
	if err := json.Unmarshal(in, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Questions) != 2 || got.Answers["คุณชอบสีอะไรมากกว่ากัน?"] != "Blue" ||
		got.Answers["คุณต้องการขนาดอะไร? (เลือกได้มากกว่า 1)"] != "S, L, ไซส์ M ถ้ามี" {
		t.Fatalf("got %s", in)
	}
	for _, bad := range []AskRequest{
		{Tabs: []string{"Color", "Size"}, Answers: []AskAnswer{{Tab: 0, Question: "q", Options: []string{"Blue"}}}, Submit: true},
		{Tabs: []string{"Size", "Color"}, Answers: []AskAnswer{{Tab: 0, Options: []string{"Blue"}}, {Tab: 1, Options: []string{"S"}}}, Submit: true},
		{Tabs: []string{"Color", "Size"}, Answers: []AskAnswer{{Tab: 0, Options: []string{"Green"}}, {Tab: 1, Options: []string{"S"}}}, Submit: true},
	} {
		if _, err := askAnswerInput(ev.Request.Input, bad); err == nil {
			t.Fatalf("must refuse %+v", bad)
		}
	}
}
