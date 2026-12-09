package world

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// codexInstructions is the developer_instructions value of a Codex argv,
// still TOML-quoted, or "" when the argv has none.
func codexInstructions(args []string) string {
	for i, a := range args {
		if a == "-c" && i+1 < len(args) && strings.HasPrefix(args[i+1], "developer_instructions=") {
			return strings.TrimPrefix(args[i+1], "developer_instructions=")
		}
	}
	return ""
}

// roomAgentsEnv is a room whose shared folder holds rules/ and AGENTS.md.
func roomAgentsEnv(t *testing.T, agents string) (*env, string) {
	t.Helper()
	e, _ := roomSpawnEnv(t)
	room := t.TempDir()
	e.col.RoomRulesDir = filepath.Join(room, "rules")
	if err := os.MkdirAll(e.col.RoomRulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if agents != "" {
		writeFile(t, filepath.Join(room, "AGENTS.md"), agents)
	}
	return e, room
}

// A room's Codex session is told about the shared skills and the base rules
// (ROOM/AGENTS.md) whether or not the admin gave the room rules; the room's
// rules, when there are some, come first.
func TestRoomCodexGetsTheSkillsIndexAndBaseRules(t *testing.T) {
	const agents = "# Skills\n\n- `/r/skills/lean-work/SKILL.md`: spend few tokens\n\nbase rule"
	e, _ := roomAgentsEnv(t, agents)
	_, args := e.col.spawnArgv("codex", "", "")
	if got, want := codexInstructions(args), tomlString(agents); got != want {
		t.Fatalf("without rules: %q, want %q", got, want)
	}
	writeFile(t, filepath.Join(e.col.RoomRulesDir, "vibe.md"), "no push\n")
	_, args = e.col.spawnArgv("codex", "", "")
	if got, want := codexInstructions(args), tomlString("no push\n\n"+agents); got != want {
		t.Fatalf("with rules: %q, want %q", got, want)
	}
	// the main service (not a room) adds nothing: root's Codex has its own AGENTS.md
	e.col.IsUserRoom = false
	if _, args = e.col.spawnArgv("codex", "", ""); codexInstructions(args) != "" {
		t.Fatalf("outside a room: %v", args)
	}
}

// developer_instructions travels in argv, so it is capped: the rules are
// never cut, the shared text is cut at its end (the skills index is at its
// start) and the agent is told where the whole file is.
func TestRoomCodexInstructionsAreCapped(t *testing.T) {
	index := "# Skills\n\n- `/r/skills/lean-work/SKILL.md`: spend few tokens\n\n"
	e, room := roomAgentsEnv(t, index+strings.Repeat("ก", 20000)+"TAIL")
	rules := strings.Repeat("r", 3000)
	writeFile(t, filepath.Join(e.col.RoomRulesDir, "vibe.md"), rules)
	text := e.col.roomInstructions()
	if len(text) > maxRoomInstructions {
		t.Fatalf("%d bytes, over the cap of %d", len(text), maxRoomInstructions)
	}
	if !strings.HasPrefix(text, rules+"\n\n"+index) {
		t.Fatalf("rules and index not kept at the start: %.200q", text)
	}
	if strings.Contains(text, "TAIL") || !strings.Contains(text, filepath.Join(room, "AGENTS.md")) || !strings.Contains(text, "ก\n\n(") {
		t.Fatalf("not cut at the end with a pointer to the file: %.200q", text[len(text)-200:])
	}
	// rules that fill the cap alone are still whole, with only the pointer
	big := strings.Repeat("R", maxRoomInstructions)
	writeFile(t, filepath.Join(e.col.RoomRulesDir, "vibe.md"), big)
	text = e.col.roomInstructions()
	if !strings.HasPrefix(text, big) || strings.Contains(text, "# Skills") || !strings.Contains(text, filepath.Join(room, "AGENTS.md")) {
		t.Fatalf("oversized rules: %d bytes, tail %q", len(text), text[len(big):])
	}
}

// room-share.py writes ROOM/AGENTS.md for every room's Codex and Antigravity:
// the skills index (path and description only) before the base rules, world
// readable; and for a room with rules ROOM/gemini/<room>.md, the rules above
// that same text, 0640, removed with the rules. The rules file itself does
// not change when only the skills do (a change of it restarts the room).
func TestRoomShareWritesTheSkillsIndexForCodexAndAgy(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil || !osUserRE.MatchString(g.Name) {
		t.Skip("no group name usable as a room")
	}
	room, src, skills, empty := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	base := filepath.Join(empty, "base.md")
	writeFile(t, base, "BASE RULE: ask before a push\n")
	writeFile(t, filepath.Join(skills, "lean-work", "SKILL.md"), "---\nname: lean-work\ndescription: How to spend few tokens.\n---\n\n# Lean work\n\nBODY OF THE SKILL\n")
	conf := filepath.Join(t.TempDir(), "share.conf")
	writeFile(t, conf, "BASE="+base+"\nSKILLS="+skills+"\nWORK="+empty+"\nDUTIES="+filepath.Join(empty, "none")+"\nROOMRULES="+src+"\n")
	script, _ := filepath.Abs(filepath.Join("..", "..", "packaging", "room-share.py"))
	run := func() {
		t.Helper()
		cmd := exec.Command(py, "-I", script)
		cmd.Env = append(os.Environ(), "AIAGENT_ROOM_DIR="+room, "AIAGENT_SHARE_CONF="+conf, "HOME="+empty)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	read := func(p string) string {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	run()
	agentsPath := filepath.Join(room, "AGENTS.md")
	agents := read(agentsPath)
	line := "- `" + room + "/skills/lean-work/SKILL.md`: How to spend few tokens."
	i, j := strings.Index(agents, line), strings.Index(agents, "BASE RULE: ask before a push")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("AGENTS.md wants the index line, then the base rules: %q", agents)
	}
	if strings.Contains(agents, "BODY OF THE SKILL") || strings.Contains(agents, "no network") {
		t.Fatalf("AGENTS.md holds more than the index and the base rules: %q", agents)
	}
	if fi, _ := os.Stat(agentsPath); fi.Mode().Perm() != 0o644 {
		t.Fatalf("AGENTS.md mode %v", fi.Mode())
	}
	combined := filepath.Join(room, "gemini", g.Name+".md")
	if _, err := os.Stat(combined); !os.IsNotExist(err) {
		t.Fatalf("a room without rules got its own file: %v", err)
	}

	writeFile(t, filepath.Join(src, g.Name+".md"), "ห้าม push\n")
	run()
	rulesPath := filepath.Join(room, "rules", g.Name+".md")
	rules := read(rulesPath)
	if got := read(combined); got != rules+"\n"+agents {
		t.Fatalf("gemini file is not the rules above AGENTS.md: %q", got)
	}
	if fi, _ := os.Stat(combined); fi.Mode().Perm() != 0o640 {
		t.Fatalf("gemini file mode %v", fi.Mode())
	}
	if strings.Contains(rules, "lean-work") {
		t.Fatalf("the rules file names the skills: %q", rules)
	}

	// a new skill reaches AGENTS.md and the gemini file, not the rules file
	writeFile(t, filepath.Join(skills, "tdd", "SKILL.md"), "---\nname: tdd\ndescription: Tests first.\n---\n")
	run()
	if got := read(rulesPath); got != rules {
		t.Fatalf("the rules file changed with the skills: %q", got)
	}
	if !strings.Contains(read(agentsPath), "/skills/tdd/SKILL.md`: Tests first.") || !strings.Contains(read(combined), "/skills/tdd/SKILL.md`: Tests first.") {
		t.Fatal("the new skill is not in the index")
	}

	if err := os.Remove(filepath.Join(src, g.Name+".md")); err != nil {
		t.Fatal(err)
	}
	run()
	if _, err := os.Stat(combined); !os.IsNotExist(err) {
		t.Fatalf("gemini file left after the rules went: %v", err)
	}
}

// The room's loop links Antigravity's GEMINI.md to the shared AGENTS.md in a
// room without rules, and to the room's own file (rules above that text) in
// a room with rules; a user's own file is kept aside, and the link goes when
// neither is there. Claude's arguments are the rules file only, as before.
func TestRoomLoopLinksAgyToTheSharedText(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	m := regexp.MustCompile(`(?s)# roomrules:begin\n(.*?)# roomrules:end`).FindStringSubmatch(launcherScript(t, "agent-loop.sh"))
	if m == nil {
		t.Fatal("no # roomrules:begin ... # roomrules:end block in agent-loop.sh")
	}
	home, dir := t.TempDir(), t.TempDir()
	rules, agents, combined := filepath.Join(dir, "rules.md"), filepath.Join(dir, "AGENTS.md"), filepath.Join(dir, "gemini.md")
	link := filepath.Join(home, ".gemini", "GEMINI.md")
	writeFile(t, link, "my own")
	run := func() (string, string) {
		t.Helper()
		cmd := exec.Command("bash", "-c", m[1]+"\nroom_rules; echo \"${rules[*]}\"")
		cmd.Env = append(os.Environ(), "HOME="+home, "AIAGENT_ROOM_RULES="+rules, "AIAGENT_ROOM_AGENTS="+agents, "AIAGENT_ROOM_GEMINI="+combined)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		to, _ := os.Readlink(link)
		return strings.TrimSpace(string(out)), to
	}
	// nothing shared yet: the user's file is left alone
	if out, to := run(); out != "" || to != "" {
		t.Fatalf("nothing shared: argv %q link %q", out, to)
	}
	if b, _ := os.ReadFile(link); string(b) != "my own" {
		t.Fatalf("user's GEMINI.md touched: %q", b)
	}
	writeFile(t, agents, "index")
	if out, to := run(); out != "" || to != agents {
		t.Fatalf("no rules: argv %q link %q, want %q", out, to, agents)
	}
	if b, _ := os.ReadFile(link + ".user"); string(b) != "my own" {
		t.Fatalf("user's GEMINI.md not kept aside: %q", b)
	}
	writeFile(t, rules, "no push")
	writeFile(t, combined, "no push\nindex")
	if out, to := run(); !strings.HasPrefix(out, "--append-system-prompt-file "+rules+" ") || to != combined {
		t.Fatalf("rules: argv %q link %q, want %q", out, to, combined)
	}
	// rules gone: back to the shared text
	for _, p := range []string{rules, combined} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, to := run(); to != agents {
		t.Fatalf("rules gone: link %q, want %q", to, agents)
	}
	if err := os.Remove(agents); err != nil {
		t.Fatal(err)
	}
	if _, to := run(); to != "" {
		t.Fatalf("nothing shared any more: link %q left", to)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("dangling link left: %v", err)
	}
}
