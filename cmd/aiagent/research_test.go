package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hotkhwan/aiagent/internal/apijob"
)

const cliTestKey = "sk-ant-api03-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz-_ZZ"

func researchFixture(t *testing.T) (state, ws, prompt string) {
	t.Helper()
	state = t.TempDir()
	ws = t.TempDir()
	if r, err := filepath.EvalSymlinks(ws); err == nil {
		ws = r
	}
	os.WriteFile(filepath.Join(state, "workspaces.json"), []byte(`{"workspaces":[{"name":"w","tmuxSession":"w","dir":"`+ws+`"}]}`), 0o600)
	prompt = filepath.Join(t.TempDir(), "p.txt")
	os.WriteFile(prompt, []byte("look at this"), 0o600)
	return
}

func TestResearchRefusedWhereTheServiceHoldsNoStore(t *testing.T) {
	state, ws, prompt := researchFixture(t)
	err := runResearch([]string{"--state-dir", state, "--dir", ws, "--prompt-file", prompt}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not enabled here") {
		t.Fatalf("err = %v", err)
	}
}

func TestResearchRefusesFolderOutsideWorkspace(t *testing.T) {
	state, _, prompt := researchFixture(t)
	if _, err := apijob.Open(state, true); err != nil {
		t.Fatal(err)
	}
	err := runResearch([]string{"--state-dir", state, "--dir", t.TempDir(), "--prompt-file", prompt}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not inside a workspace") {
		t.Fatalf("err = %v", err)
	}
}

func TestResearchRunsFakeClaudeAndPrintsPathAndCostNotTheKey(t *testing.T) {
	state, ws, prompt := researchFixture(t)
	st, _ := apijob.Open(state, true)
	if err := st.SetKey(cliTestKey); err != nil {
		t.Fatal(err)
	}
	bin, _ := filepath.Abs("../../internal/apijob/testdata")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CLAUDE_DIR", t.TempDir())
	var out, errb bytes.Buffer
	if err := runResearch([]string{"--state-dir", state, "--dir", ws, "--prompt-file", prompt, "--model", "haiku", "--budget", "2"}, &out, &errb); err != nil {
		t.Fatalf("%v %s", err, errb.String())
	}
	s := out.String()
	if !strings.Contains(s, "job ") || !strings.Contains(s, filepath.Join(ws, ".aiagent", "jobs")) || !strings.Contains(s, "$0.2500") {
		t.Fatalf("output %q", s)
	}
	aud, _ := os.ReadFile(filepath.Join(state, "audit.jsonl"))
	for _, x := range []string{s, errb.String(), string(aud)} {
		if strings.Contains(x, cliTestKey) || strings.Contains(x, cliTestKey[10:40]) {
			t.Fatal("key in output or audit")
		}
	}
	if !strings.Contains(string(aud), "aiagent.apiJobStart") {
		t.Fatalf("no audit: %s", aud)
	}
}
