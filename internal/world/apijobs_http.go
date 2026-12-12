// internal/world/apijobs_http.go
//
// The admin API of the research and review jobs billed to an Anthropic API key
// (internal/apijob, docs/API_KEY_JOBS.md). None of these routes is in
// userRoutes, so a user token gets 403 from the gate, and a phone is refused
// by deviceMay. The handlers also require the ROOT admin token: an admin-duty
// account is an admin in what it may do but must not read or set the key.
//
//	GET    /aiagent/api/api-jobs         key status (set, last4), settings, spend
//	PUT    /aiagent/api/api-jobs/key     {"key"}  set
//	DELETE /aiagent/api/api-jobs/key     remove
//	PUT    /aiagent/api/api-jobs/config  {"perJobUsd","dailyCapUsd","maxConcurrent","model"}
//	POST   /aiagent/api/api-jobs         {"workspace","subdir","prompt","model","budgetUsd","web"}
//	GET    /aiagent/api/api-jobs/:id     status and result text
//
// A room's instance mounts none of this: it never holds the key.
package world

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/hotkhwan/aiagent/internal/apijob"
)

var apiJobIDRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// rootAdmin is the root admin token itself: not a user, an admin-duty account
// or a phone.
func rootAdmin(id Identity) bool {
	return id.Role == RoleAdmin && id.UserID == "" && id.DeviceID == ""
}

// jobStore opens the store once. A room's instance has none.
func (s *Service) jobStore() *apijob.Store {
	s.apiOnce.Do(func() {
		if s.Collector != nil && s.Collector.IsUserRoom {
			return
		}
		st, err := apijob.Open(s.Store.dir, true)
		if err == nil {
			s.apiStore = st
		}
	})
	return s.apiStore
}

func (s *Service) mountAPIJobs(api fiber.Router) {
	if s.Collector != nil && s.Collector.IsUserRoom {
		return
	}
	s.jobStore() // makes the folder, so `aiagent research` knows this service has it
	api.Get("/api-jobs", s.apiJobsGuard(s.handleAPIJobsSummary))
	api.Put("/api-jobs/key", s.apiJobsGuard(s.handleAPIKeySet))
	api.Delete("/api-jobs/key", s.apiJobsGuard(s.handleAPIKeyRemove))
	api.Put("/api-jobs/config", s.apiJobsGuard(s.handleAPIJobsConfig))
	api.Post("/api-jobs", s.apiJobsGuard(s.handleAPIJobCreate))
	api.Get("/api-jobs/:id", s.apiJobsGuard(s.handleAPIJobGet))
}

func (s *Service) apiJobsGuard(h fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		if !rootAdmin(identity(c)) {
			return c.Status(fiber.StatusForbidden).JSON(failEnv("AIAGENT_ADMIN_ONLY", "ต้องใช้ token ของ admin หลัก"))
		}
		if s.jobStore() == nil {
			return c.Status(fiber.StatusConflict).JSON(failEnv("AIAGENT_NO_API_JOBS", "เครื่องนี้ไม่มีที่เก็บ key สำหรับงานวิจัย"))
		}
		return h(c)
	}
}

func (s *Service) runner() *apijob.Runner {
	home, _ := os.UserHomeDir()
	return &apijob.Runner{Store: s.apiStore, Exec: s.apiExec, Home: home}
}

func apiJobsView(sum apijob.Summary) fiber.Map {
	last4 := ""
	if sum.KeySet {
		last4 = "…" + sum.Last4
	}
	return fiber.Map{"keySet": sum.KeySet, "last4": last4, "config": sum.Config,
		"spentToday": sum.SpentToday, "spentMonth": sum.SpentMonth, "running": sum.Running,
		"hardMaxJobUsd": sum.HardMaxJob, "hardMaxDailyUsd": sum.HardMaxDay}
}

func (s *Service) handleAPIJobsSummary(c fiber.Ctx) error {
	return c.JSON(okEnv(apiJobsView(s.apiStore.Summary(time.Now()))))
}

func (s *Service) handleAPIKeySet(c fiber.Ctx) error {
	var in struct {
		Key string `json:"key"`
	}
	if err := decodeStrict(c, &in); err != nil {
		return s.fail(c, err)
	}
	key := strings.TrimSpace(in.Key)
	in.Key = ""
	if err := apijob.ValidateKey(key); err != nil {
		return s.fail(c, ErrBadRequest("ไม่ใช่ Anthropic API key ที่ถูกต้อง: "+err.Error()))
	}
	// the key is not a parameter: the audit holds the operation, never the value
	return s.mutate(c, "aiagent.apiKey", []string{"anthropic", "set"}, func() (any, error) {
		if err := s.apiStore.SetKey(key); err != nil {
			return nil, &APIError{statusShown, "AIAGENT_API_KEY_FAILED", "บันทึกไม่สำเร็จ"}
		}
		return apiJobsView(s.apiStore.Summary(time.Now())), nil
	})
}

func (s *Service) handleAPIKeyRemove(c fiber.Ctx) error {
	return s.mutate(c, "aiagent.apiKey", []string{"anthropic", "remove"}, func() (any, error) {
		if err := s.apiStore.RemoveKey(); err != nil {
			return nil, &APIError{statusShown, "AIAGENT_API_KEY_FAILED", "ลบไม่สำเร็จ"}
		}
		return apiJobsView(s.apiStore.Summary(time.Now())), nil
	})
}

func (s *Service) handleAPIJobsConfig(c fiber.Ctx) error {
	var in apijob.Config
	if err := decodeStrict(c, &in); err != nil {
		return s.fail(c, err)
	}
	return s.mutate(c, "aiagent.apiJobsConfig", []string{in.Model}, func() (any, error) {
		if err := s.apiStore.SetConfig(in); err != nil {
			return nil, ErrBadRequest(err.Error())
		}
		return apiJobsView(s.apiStore.Summary(time.Now())), nil
	})
}

func (s *Service) handleAPIJobCreate(c fiber.Ctx) error {
	var in struct {
		Workspace string  `json:"workspace"`
		Subdir    string  `json:"subdir"`
		Prompt    string  `json:"prompt"`
		Model     string  `json:"model"`
		BudgetUSD float64 `json:"budgetUsd"`
		Web       *bool   `json:"web"`
	}
	if err := decodeStrict(c, &in); err != nil {
		return s.fail(c, err)
	}
	root := ""
	if s.Collector != nil {
		for _, w := range s.Collector.Workspaces {
			if w.name == in.Workspace {
				root = w.dir
			}
		}
	}
	if root == "" {
		return s.fail(c, ErrBadRequest("ไม่มี workspace ชื่อนี้"))
	}
	job := apijob.Job{Root: root, Dir: filepath.Join(root, in.Subdir), Prompt: in.Prompt, Model: in.Model, BudgetUSD: in.BudgetUSD, Web: in.Web == nil || *in.Web}
	return s.mutate(c, "aiagent.apiJobStart", []string{in.Workspace, in.Subdir, in.Model}, func() (any, error) {
		p, err := s.runner().Prepare(job)
		if err != nil {
			code := "AIAGENT_BAD_REQUEST"
			status := 400
			switch err {
			case apijob.ErrDailyCap, apijob.ErrBusy:
				code, status = "AIAGENT_API_JOB_LIMIT", 429
			}
			return nil, &APIError{status, code, err.Error()}
		}
		go p.Run(context.Background())
		return fiber.Map{"id": p.ID}, nil
	})
}

func (s *Service) handleAPIJobGet(c fiber.Ctx) error {
	id := c.Params("id")
	if !apiJobIDRE.MatchString(id) {
		return s.fail(c, ErrNotFound("ไม่พบงานนี้"))
	}
	e, ok := s.apiStore.Job(id)
	if !ok {
		return s.fail(c, ErrNotFound("ไม่พบงานนี้"))
	}
	out := fiber.Map{"id": e.ID, "status": e.Status, "costUsd": e.CostUSD, "billed": e.Billed, "model": e.Model}
	if e.Status != "running" {
		out["resultPath"] = filepath.Join(e.Dir, "result.json")
		out["text"], out["error"] = apijob.ReadResult(e.Dir), e.Err
	}
	return c.JSON(okEnv(out))
}
