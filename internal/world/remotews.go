// internal/world/remotews.go
//
// A room's remote workspace (v1.32.8): the room's agents work on ANOTHER
// machine, reached with `ssh <host>` using the user's own ssh config and key
// as before. An admin sets one optional {host, path} per room; a new session
// may then be opened "on" it.
//
// What the server does with it: validates it strictly, stores it with the
// room's rules (user-rules.json, 0600), and tells the agent, as instructions
// text only. What the server never does: connect to the host, read a key or an
// ssh config, put the values in a shell string, or trust a host/path a
// browser sent (it is compared with the stored value). The session itself
// starts in the room's own local default work folder.
package world

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/gofiber/fiber/v3"
)

const (
	// the main service tells a room which remote workspace a new session is
	// for; a room trusts them as it trusts creatorHeader (only the main
	// service holds the room's token; a browser's own are never passed on)
	remoteHostHeader = "X-Aiagent-Remote-Host"
	remotePathHeader = "X-Aiagent-Remote-Path"
)

// RemoteWorkspace is an ssh Host alias and an absolute folder on that host.
type RemoteWorkspace struct {
	Host string `json:"host"`
	Path string `json:"path"`
}

var (
	// a Host alias of ~/.ssh/config: never a user@, never a leading dash
	remoteHostRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	remotePathRE = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]{1,200}$`)
)

// cleanRemoteWorkspace validates host and path and gives the stored form
// (path without a trailing slash). Nothing here is ever quoted or escaped:
// what does not match is refused.
func cleanRemoteWorkspace(host, path string) (RemoteWorkspace, error) {
	host, path = strings.TrimSpace(host), strings.TrimSpace(path)
	if !remoteHostRE.MatchString(host) {
		return RemoteWorkspace{}, ErrBadRequest("host ต้องเป็นชื่อ Host ใน ssh config (A-Z a-z 0-9 . _ - ไม่เกิน 63 ตัว ขึ้นต้นด้วยตัวอักษรหรือตัวเลข)")
	}
	if len(path) > 1 {
		path = strings.TrimSuffix(path, "/")
	}
	if !remotePathRE.MatchString(path) {
		return RemoteWorkspace{}, ErrBadRequest("path ต้องเป็น path เต็มที่ขึ้นต้นด้วย / ใช้ได้เฉพาะ A-Z a-z 0-9 . _ / @ + - ไม่เกิน 200 ตัว")
	}
	for _, seg := range strings.Split(path[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return RemoteWorkspace{}, ErrBadRequest("path ห้ามมี .. หรือ . หรือ // ")
		}
	}
	return RemoteWorkspace{Host: host, Path: path}, nil
}

// remoteInstructionBlock is the fixed text added to the instructions of a
// session on a remote workspace. rw has been through cleanRemoteWorkspace.
func remoteInstructionBlock(rw RemoteWorkspace) string {
	return "Work on " + rw.Host + " over ssh: use `ssh " + rw.Host + "` and stay inside " + rw.Path + ". " +
		"This folder on this machine is only your launch folder. Do not look at anything else on this machine. " +
		"The room rules above stay authoritative; this note only says where the code is."
}

// ---- storage: beside the rules, same file and mode ----

// remoteFor is a room's remote workspace. A file that cannot be read gives
// none: a session is then refused, not sent anywhere.
func (s *Service) remoteFor(room string) (RemoteWorkspace, bool) {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	f, err := s.loadRulesFile()
	if err != nil {
		return RemoteWorkspace{}, false
	}
	rw, ok := f.Remotes[room]
	return rw, ok
}

func (s *Service) remotesNow() map[string]RemoteWorkspace {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	f, err := s.loadRulesFile()
	if err != nil || len(f.Remotes) == 0 {
		return nil
	}
	out := make(map[string]RemoteWorkspace, len(f.Remotes))
	for k, v := range f.Remotes {
		out[k] = v
	}
	return out
}

func (s *Service) setRemote(room string, rw RemoteWorkspace) error {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	f, err := s.loadRulesFile()
	if err != nil {
		return err
	}
	if f.Remotes == nil {
		f.Remotes = map[string]RemoteWorkspace{}
	}
	f.Remotes[room] = rw
	return s.saveRulesFile(f)
}

func (s *Service) deleteRemote(room string) error {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	f, err := s.loadRulesFile()
	if err != nil {
		return err
	}
	delete(f.Remotes, room)
	return s.saveRulesFile(f)
}

// ---- routes: admin and admin-duty accounts only (a user's route list has none) ----

// knownRoom: a room of a live token, from the token store.
func (s *Service) knownRoom(room string) error {
	if !osUserRE.MatchString(room) {
		return ErrBadRequest("ชื่อห้องไม่ถูกต้อง")
	}
	st, err := s.Store.Load()
	if err != nil {
		return err
	}
	for _, u := range st.Users {
		if u.OSUser == room && u.Hash != "" {
			return nil
		}
	}
	return ErrNotFound("ไม่พบห้องนี้")
}

func remoteAnswer(room string, rw RemoteWorkspace, ok bool) fiber.Map {
	if !ok {
		return fiber.Map{"room": room, "remoteWorkspace": nil}
	}
	return fiber.Map{"room": room, "remoteWorkspace": rw}
}

func (s *Service) handleGetRemote(c fiber.Ctx) error {
	room := strings.Clone(c.Params("room"))
	if err := s.knownRoom(room); err != nil {
		return s.fail(c, err)
	}
	rw, ok := s.remoteFor(room)
	return c.JSON(okEnv(remoteAnswer(room, rw, ok)))
}

func (s *Service) handleSetRemote(c fiber.Ctx) error {
	room := strings.Clone(c.Params("room"))
	var body RemoteWorkspace
	if err := c.Bind().Body(&body); err != nil {
		return s.fail(c, ErrBadRequest("ข้อมูลที่ส่งมาไม่ใช่ JSON ที่ถูกต้อง"))
	}
	body.Host, body.Path = strings.Clone(body.Host), strings.Clone(body.Path)
	return s.mutate(c, "aiagent.remoteWorkspaceSet", []string{room, body.Host, body.Path}, func() (any, error) {
		if err := s.knownRoom(room); err != nil {
			return nil, err
		}
		rw, err := cleanRemoteWorkspace(body.Host, body.Path)
		if err != nil {
			return nil, err
		}
		if err := s.setRemote(room, rw); err != nil {
			return nil, err
		}
		return remoteAnswer(room, rw, true), nil
	})
}

func (s *Service) handleDeleteRemote(c fiber.Ctx) error {
	room := strings.Clone(c.Params("room"))
	return s.mutate(c, "aiagent.remoteWorkspaceDelete", []string{room}, func() (any, error) {
		if err := s.knownRoom(room); err != nil {
			return nil, err
		}
		if err := s.deleteRemote(room); err != nil {
			return nil, err
		}
		return remoteAnswer(room, RemoteWorkspace{}, false), nil
	})
}

func (s *Service) mountRemote(api fiber.Router) {
	api.Get("/rooms/:room/remote-workspace", s.handleGetRemote)
	api.Put("/rooms/:room/remote-workspace", s.handleSetRemote)
	api.Delete("/rooms/:room/remote-workspace", s.handleDeleteRemote)
}

// ---- opening a session on it ----

// remoteSessionRequest runs in the main service on a new-session request for
// `room`. A request that names a remote workspace is held to the stored one
// (a different host or path, or none stored, is 400), its worktree is
// forbidden, and the room is told the target in headers; the body it gets has
// no local workspace. Any other request goes on unchanged.
func (s *Service) remoteSessionRequest(body []byte, room string, extra map[string]string) ([]byte, map[string]string, error) {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body, extra, nil // the room answers a body that is not JSON
	}
	var typ string
	if raw, ok := m["workspaceType"]; ok && json.Unmarshal(raw, &typ) != nil {
		return nil, nil, ErrBadRequest("workspaceType ต้องเป็นข้อความ")
	}
	switch typ {
	case "", "local":
		delete(m, "workspaceType")
		delete(m, "remote")
		out, err := json.Marshal(m)
		return out, extra, err
	case "remote":
	default:
		return nil, nil, ErrBadRequest("workspaceType ต้องเป็น local หรือ remote")
	}
	want, ok := s.remoteFor(room)
	if !ok {
		return nil, nil, ErrBadRequest("ห้องนี้ไม่มี remote workspace")
	}
	var got RemoteWorkspace
	dec := json.NewDecoder(bytes.NewReader(m["remote"]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil || got != want {
		return nil, nil, ErrBadRequest("remote workspace ที่ขอไม่ตรงกับที่ admin ตั้งไว้ให้ห้องนี้")
	}
	if raw, ok := m["worktree"]; ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("false")) && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil, ErrBadRequest("remote workspace ใช้ git worktree ไม่ได้")
	}
	m["workspace"] = json.RawMessage(`""`)
	m["worktree"] = json.RawMessage(`false`)
	delete(m, "remote")
	out, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	hdr := map[string]string{}
	for k, v := range extra {
		hdr[k] = v
	}
	hdr[remoteHostHeader], hdr[remotePathHeader] = want.Host, want.Path
	return out, hdr, nil
}

// remoteFromHeaders is what a room reads from the main service: the target
// of a "remote" new session, validated again.
func remoteFromHeaders(host, path string) (*RemoteWorkspace, error) {
	rw, err := cleanRemoteWorkspace(host, path)
	if err != nil {
		return nil, err
	}
	return &rw, nil
}

// withRemote puts remoteWorkspace into a room's snapshot answer.
func withRemote(b []byte, rw RemoteWorkspace) []byte {
	var env struct {
		Code    string                     `json:"code"`
		Details map[string]json.RawMessage `json:"details"`
	}
	if json.Unmarshal(b, &env) != nil || env.Details == nil {
		return b
	}
	j, err := json.Marshal(rw)
	if err != nil {
		return b
	}
	env.Details["remoteWorkspace"] = j
	out, err := json.Marshal(env)
	if err != nil {
		return b
	}
	return out
}
