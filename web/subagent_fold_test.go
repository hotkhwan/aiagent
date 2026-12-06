package web

import (
	"strings"
	"testing"
)

// Owner, 2026-12-06: sub-agents belong under their main agent. The village
// draws no character per sub-agent; the main agent's card and panel count
// them, running and finished.
func TestVillageDrawsNoSubAgentOfItsOwn(t *testing.T) {
	app := readWebFile(t, "app.js")
	if strings.Contains(jsFunc(t, app, "actorsFor"), "kind: 'sub'") {
		t.Error("actorsFor must not add an actor per sub-agent")
	}
	if !strings.Contains(jsFunc(t, app, "sessionCard"), "subTallyText(sess)") {
		t.Error("the List card must show the sub-agent tally")
	}
}

func TestSubAgentTallyText(t *testing.T) {
	var got []string
	runChipJS(t, []string{"subTally", "subTallyText"}, `console.log(JSON.stringify([
  subTallyText({ subAgentTally: { running: 1, done: 2 }, subAgents: [] }),
  subTallyText({ subAgentTally: { running: 0, done: 4 } }),
  subTallyText({ subAgents: [{ status: 'running' }, { status: 'done' }] }),
  subTallyText({})
]))`, &got)
	want := []string{"3 ตัวช่วย (ทำอยู่ 1)", "4 ตัวช่วย", "2 ตัวช่วย (ทำอยู่ 1)", ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("subTallyText = %q, want %q", got, want)
	}
}
