// internal/world/claudetoken.go
//
// The host-wide Claude sign-in every room uses (--os-users): one token made
// with `claude setup-token`, kept in /etc/aiagent/claude.env and handed to the
// rooms by systemd (EnvironmentFile= in aiagent-user@ and aiagent-user-tmux@).
// packaging/claude-token.sh writes the same file from a root terminal; this is
// the same thing done from the web.
//
// The service cannot write /etc (ProtectSystem=strict in aiagent@.service), so
// the write runs as `aiagent claude-token ...` in a pane of the tmux server,
// outside that sandbox, the way sign-ins and logouts already do. tmux is given
// the argv, never a shell line. The token itself never passes through the
// service: `aiagent claude-token save` reads it off the setup-token pane,
// closes that pane, and writes the file.
package world

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
)

// claudeTokenPane is the tmux session `claude setup-token` runs in, and
// claudeTokenSavePane the one `aiagent claude-token save|remove` runs in.
const (
	claudeTokenPane     = "aiagent-login-claude-token"
	claudeTokenSavePane = "aiagent-claude-token-save"
)

// ClaudeEnvPath is where the token is kept; packaging/claude-token.sh uses it too.
const ClaudeEnvPath = "/etc/aiagent/claude.env"

var (
	// the check packaging/claude-token.sh makes
	claudeTokenRE = regexp.MustCompile(`^sk-ant-oat[A-Za-z0-9_-]{20,}$`)
	// the same shape found on a screen
	claudeTokenFindRE = regexp.MustCompile(`sk-ant-oat[A-Za-z0-9_-]{20,}`)
	// the rooms the token is handed to, as `systemctl list-units` names them
	claudeRoomUnitRE = regexp.MustCompile(`^aiagent-user(-tmux)?@[a-z][a-z0-9-]{1,30}\.service$`)
)

// ClaudeEnv is the token file and the rooms that read it.
type ClaudeEnv struct {
	Path   string
	Runner Runner // systemctl and tmux
	Tmux   string // tmux binary, for SaveFromPane
}

// Status says whether a token is set and when it was written. The file is
// never read.
func (e ClaudeEnv) Status() (bool, time.Time) {
	fi, err := os.Stat(e.Path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return false, time.Time{}
	}
	return true, fi.ModTime()
}

// Set checks token, writes the file as packaging/claude-token.sh does and
// restarts the rooms. It returns the rooms restarted.
func (e ClaudeEnv) Set(ctx context.Context, token string) ([]string, error) {
	token = strings.Join(strings.Fields(token), "")
	if !claudeTokenRE.MatchString(token) {
		return nil, ErrBadRequest("ไม่ใช่ token จาก claude setup-token จึงไม่ได้เปลี่ยนอะไร")
	}
	if err := e.write("CLAUDE_CODE_OAUTH_TOKEN=" + token + "\n"); err != nil {
		return nil, err
	}
	return e.restartRooms(ctx)
}

// write puts content in place atomically: a 0600 file beside the old one,
// renamed over it. A failed write leaves no file behind.
func (e ClaudeEnv) write(content string) error {
	if err := os.MkdirAll(filepath.Dir(e.Path), 0o700); err != nil {
		return errors.New("สร้างโฟลเดอร์ของ token ไม่ได้: " + err.Error())
	}
	tmp := e.Path + ".new"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("เขียนไฟล์ token ไม่ได้: " + err.Error())
	}
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Chmod(0o600) // whatever the umask
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, e.Path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return errors.New("เขียนไฟล์ token ไม่ได้: " + err.Error())
	}
	return nil
}

// restartRooms restarts the running rooms so they read the file again, as
// packaging/claude-token.sh does. --no-block: the restarts are queued, so a
// slow room does not hold the web's request.
func (e ClaudeEnv) restartRooms(ctx context.Context) ([]string, error) {
	out, err := e.Runner.Run(ctx, "systemctl", "list-units", "--plain", "--no-legend", "--state=active", "aiagent-user-tmux@*", "aiagent-user@*.service")
	if err != nil {
		return nil, errors.New("อ่านรายชื่อห้องไม่ได้: " + truncateRunes(strings.TrimSpace(string(out)), 200))
	}
	var rooms []string
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) > 0 && claudeRoomUnitRE.MatchString(f[0]) {
			rooms = append(rooms, f[0])
		}
	}
	if len(rooms) == 0 {
		return rooms, nil
	}
	if out, err := e.Runner.Run(ctx, "systemctl", append([]string{"restart", "--no-block"}, rooms...)...); err != nil {
		return nil, errors.New("เริ่มห้องใหม่ไม่ได้: " + truncateRunes(strings.TrimSpace(string(out)), 200))
	}
	return rooms, nil
}

// Remove takes the token away and restarts the rooms; they go back to their
// own sign-in. No token is not an error.
func (e ClaudeEnv) Remove(ctx context.Context) ([]string, error) {
	if err := os.Remove(e.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("ลบไฟล์ token ไม่ได้: " + err.Error())
	}
	return e.restartRooms(ctx)
}

// SaveFromPane reads the token `claude setup-token` printed in the tmux
// session pane, closes that session (the token leaves tmux's memory with it,
// whatever happens next) and sets it. The screen must hold exactly one token.
func (e ClaudeEnv) SaveFromPane(ctx context.Context, pane string) ([]string, error) {
	// -J joins a line tmux wrapped, -S - reads the whole history
	screen, _ := e.Runner.Run(ctx, e.Tmux, "capture-pane", "-p", "-J", "-S", "-", "-t", "="+pane+":")
	_, _ = e.Runner.Run(context.WithoutCancel(ctx), e.Tmux, "kill-session", "-t", "="+pane)
	found := map[string]bool{}
	for _, t := range claudeTokenFindRE.FindAllString(string(screen), -1) {
		found[t] = true
	}
	if len(found) != 1 {
		return nil, ErrConflict("ไม่พบ token เดียวบนหน้าจอของ claude setup-token ให้เริ่มใหม่")
	}
	var token string
	for t := range found {
		token = t
	}
	return e.Set(ctx, token)
}

// ClaudeTokenSetup lets the admin set the rooms' token from the web. Set only
// with --os-users; nil means there are no rooms to hand a token to.
type ClaudeTokenSetup struct {
	Env ClaudeEnv // only Path is used here: the status
	Exe string    // this binary, run in tmux as `Exe claude-token save|remove`
	mu  sync.Mutex
}

// ClaudeTokenStatus is what the Accounts page shows. Never the token.
type ClaudeTokenStatus struct {
	Available bool       `json:"available"`
	Set       bool       `json:"set"`
	SetAt     *time.Time `json:"setAt,omitempty"`
	Busy      bool       `json:"busy,omitempty"`
	Login     *LoginFlow `json:"login,omitempty"`
}

func (s *Service) mountClaudeToken(api fiber.Router) {
	api.Get("/claude-token", s.handleClaudeToken)
	api.Post("/claude-token/start", s.handleClaudeTokenStart)
	api.Post("/claude-token/code", s.handleClaudeTokenCode)
	api.Post("/claude-token/cancel", s.handleClaudeTokenCancel)
	api.Post("/claude-token/remove", s.handleClaudeTokenRemove)
}

var errNoRooms = ErrConflict("ใช้ได้เฉพาะเครื่องที่เปิดห้องแยกตามผู้ใช้ (--os-users)")

func (s *Service) claudeTokenStatus(ctx context.Context, withFlow bool) ClaudeTokenStatus {
	ct := s.ClaudeToken
	if ct == nil {
		return ClaudeTokenStatus{}
	}
	st := ClaudeTokenStatus{Available: true}
	if set, at := ct.Env.Status(); set {
		st.Set, st.SetAt = true, &at
	}
	if !withFlow {
		return st
	}
	// a code being checked holds the lock; reading the flow then would close
	// the finished setup-token pane before its token is saved
	if !ct.mu.TryLock() {
		st.Busy = true
		return st
	}
	defer ct.mu.Unlock()
	st.Login = s.Collector.loginFlow(ctx, "claude-token")
	return st
}

func (s *Service) handleClaudeToken(c fiber.Ctx) error {
	return c.JSON(okEnv(s.claudeTokenStatus(c.Context(), true)))
}

// claudeTokenOp runs fn audited, rate-limited and one at a time.
func (s *Service) claudeTokenOp(c fiber.Ctx, rpc string, params []string, fn func(ct *ClaudeTokenSetup) (*LoginFlow, error)) error {
	return s.mutate(c, rpc, params, func() (any, error) {
		ct := s.ClaudeToken
		if ct == nil {
			return nil, errNoRooms
		}
		if !ct.mu.TryLock() {
			return nil, ErrConflict("กำลังทำอีกคำสั่งของ Claude สำหรับทุกห้องอยู่ รอสักครู่")
		}
		f, err := fn(ct)
		ct.mu.Unlock()
		st := s.claudeTokenStatus(c.Context(), false)
		st.Login = f
		return st, err
	})
}

func (s *Service) handleClaudeTokenStart(c fiber.Ctx) error {
	return s.claudeTokenOp(c, "aiagent.claudeTokenStart", nil, func(*ClaudeTokenSetup) (*LoginFlow, error) {
		return s.Collector.startLoginPane(c.Context(), "claude-token", s.Collector.ClaudeBin(), []string{"setup-token"})
	})
}

// handleClaudeTokenCode types the code, waits for setup-token to print the
// token, and has `aiagent claude-token save` take it off the pane. The code
// goes to the audit log only as part of the params digest, as for sign-ins.
func (s *Service) handleClaudeTokenCode(c fiber.Ctx) error {
	var body struct {
		Code string `json:"code"`
	}
	if err := c.Bind().Body(&body); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(failEnv("AIAGENT_BAD_REQUEST", "ข้อมูลที่ส่งมาไม่ใช่ JSON ที่ถูกต้อง"))
	}
	code := strings.TrimSpace(body.Code)
	return s.claudeTokenOp(c, "aiagent.claudeTokenCode", []string{code}, func(ct *ClaudeTokenSetup) (*LoginFlow, error) {
		if !pastedCodeRE.MatchString(code) {
			return nil, &APIError{400, "AIAGENT_BAD_CODE", "รูปแบบไม่ใช่โค้ด login"}
		}
		ctx := c.Context()
		col := s.Collector
		if err := col.typeLoginCode(ctx, "claude-token", code); err != nil {
			return nil, err
		}
		// whatever happens below, no pane is left holding a token
		defer func() { _, _ = col.tmux(context.WithoutCancel(ctx), "kill-session", "-t", "="+claudeTokenPane) }()
		if ok, why := col.waitSetupToken(ctx); !ok {
			return nil, &APIError{statusShown, "AIAGENT_LOGIN_FAILED", "claude setup-token ไม่ได้ให้ token: " + why}
		}
		return nil, col.claudeTokenPane(ctx, ct, "save", "--pane", claudeTokenPane, "--tmux", col.TmuxPath, "--env", ct.Env.Path)
	})
}

func (s *Service) handleClaudeTokenCancel(c fiber.Ctx) error {
	return s.claudeTokenOp(c, "aiagent.claudeTokenCancel", nil, func(*ClaudeTokenSetup) (*LoginFlow, error) {
		return nil, s.Collector.CancelLogin(c.Context(), "claude-token")
	})
}

func (s *Service) handleClaudeTokenRemove(c fiber.Ctx) error {
	return s.claudeTokenOp(c, "aiagent.claudeTokenRemove", nil, func(ct *ClaudeTokenSetup) (*LoginFlow, error) {
		return nil, s.Collector.claudeTokenPane(c.Context(), ct, "remove", "--env", ct.Env.Path)
	})
}

// waitSetupToken waits up to 20 s for the setup-token pane to show a token.
// The screen is looked at, never kept; when no token comes, why is the CLI's
// own last words, redacted.
func (c *Collector) waitSetupToken(ctx context.Context) (ok bool, why string) {
	target := "=" + claudeTokenPane + ":"
	screen, seen := "", ""
	for i := 0; i < 80 && ctx.Err() == nil; i++ {
		st, err := c.tmux(ctx, "display-message", "-p", "-t", target, "#{pane_dead} #{pane_dead_status}")
		if err != nil {
			return false, "tmux: " + truncateRunes(Redact(strings.TrimSpace(st)), 160)
		}
		dead := strings.HasPrefix(strings.TrimSpace(st), "1")
		screen, _ = c.tmux(ctx, "capture-pane", "-p", "-J", "-S", "-", "-t", target)
		// a token caught while the CLI is still drawing it may be cut short:
		// it counts once the CLI has ended or it reads the same twice
		t := claudeTokenFindRE.FindString(screen)
		if t != "" && (dead || t == seen) {
			return true, ""
		}
		if dead {
			break
		}
		seen = t
		c.sleep(250 * time.Millisecond)
	}
	return false, paneReason(screen)
}

// claudeTokenPane runs `aiagent claude-token <args>` in a tmux pane, outside
// the service's sandbox (argv, no shell), and says why it failed if it did.
func (c *Collector) claudeTokenPane(ctx context.Context, ct *ClaudeTokenSetup, args ...string) error {
	out, status, err := c.runInTmux(ctx, claudeTokenSavePane, "", append([]string{ct.Exe, "claude-token"}, args...)...)
	if err == nil && status != 0 {
		err = errors.New(paneReason(out))
	}
	if err != nil {
		return &APIError{statusShown, "AIAGENT_CLAUDE_TOKEN_FAILED", truncateRunes(Redact(err.Error()), 300)}
	}
	return nil
}
