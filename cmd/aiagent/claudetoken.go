package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hotkhwan/aiagent/internal/world"
)

// claudeTokenCmd sets or removes every room's Claude token
// (internal/world/claudetoken.go). The web runs it as root in a tmux pane,
// outside the service's sandbox; it prints no token.
//
//	aiagent claude-token save --pane NAME [--tmux PATH] [--env FILE]
//	aiagent claude-token remove [--env FILE]
func claudeTokenCmd(args []string) {
	if len(args) == 0 || (args[0] != "save" && args[0] != "remove") {
		fmt.Fprintln(os.Stderr, "usage: aiagent claude-token save --pane NAME | remove")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("aiagent claude-token "+args[0], flag.ExitOnError)
	pane := fs.String("pane", "", "the tmux session `claude setup-token` ran in")
	tmux := fs.String("tmux", "tmux", "tmux binary")
	env := fs.String("env", world.ClaudeEnvPath, "the token file the rooms read")
	_ = fs.Parse(args[1:])
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "aiagent claude-token: run as root")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	e := world.ClaudeEnv{Path: *env, Runner: world.ExecRunner{}, Tmux: *tmux}
	var rooms []string
	var err error
	if args[0] == "save" {
		if *pane == "" {
			fmt.Fprintln(os.Stderr, "aiagent claude-token save: --pane is needed")
			os.Exit(2)
		}
		rooms, err = e.SaveFromPane(ctx, *pane)
	} else {
		rooms, err = e.Remove(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, world.Redact(err.Error()))
		os.Exit(1)
	}
	if len(rooms) == 0 {
		rooms = []string{"none"}
	}
	fmt.Println("done; rooms restarting:", strings.Join(rooms, " "))
}
