// internal/world/modeltiers.go
//
// One model policy for every CLI (owner, 2026-12-09): three tiers per
// provider. A session starts on the mid model, which is the existing
// per-provider default (ModelDefaults); hard work uses the top model;
// sub-agents and mechanical work use the small one.
//
// Top and small are the admin's choice from the CLI's own model list (POST
// /policy/tiers). Only Claude's are seeded: nothing in the product ranks the
// Codex or Antigravity lists, so those stay unset until the admin picks, and
// an unset tier is never guessed. GET /models carries the table ("tiers"),
// which is what the right-model skill calls "the model list in aiagent".
//
// The tiers also order models for the return to the default when a task is
// really finished (modelrevert.go): a model no tier names has no rank and is left alone.
package world

import (
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

const (
	DefaultClaudeTopModel   = "claude-opus-5-5"
	DefaultClaudeSmallModel = "claude-haiku-5-5"
)

// ModelTiers are the top and small model of each provider; "" = not chosen.
type ModelTiers struct {
	ClaudeTop   string `json:"claudeTop"`
	ClaudeSmall string `json:"claudeSmall"`
	CodexTop    string `json:"codexTop"`
	CodexSmall  string `json:"codexSmall"`
	AgyTop      string `json:"agyTop"`
	AgySmall    string `json:"agySmall"`
}

func (t *ModelTiers) fields() []*string {
	return []*string{&t.ClaudeTop, &t.ClaudeSmall, &t.CodexTop, &t.CodexSmall, &t.AgyTop, &t.AgySmall}
}

// clean drops what is not a model id (policy.json is hand-editable) and seeds
// Claude's two tiers.
func (t *ModelTiers) clean() {
	for _, v := range t.fields() {
		if !modelIDRE.MatchString(*v) {
			*v = ""
		}
	}
	if t.ClaudeTop == "" {
		t.ClaudeTop = DefaultClaudeTopModel
	}
	if t.ClaudeSmall == "" {
		t.ClaudeSmall = DefaultClaudeSmallModel
	}
}

func (t ModelTiers) of(provider string) (top, small string) {
	switch provider {
	case "claude":
		return t.ClaudeTop, t.ClaudeSmall
	case "codex":
		return t.CodexTop, t.CodexSmall
	case "agy":
		return t.AgyTop, t.AgySmall
	}
	return "", ""
}

// midFor is the model a session of the provider starts on: a room user's
// Claude default (claudeNew) inside a room, the admin's otherwise.
func (d ModelDefaults) midFor(provider string, userRoom bool) string {
	switch provider {
	case "claude":
		if userRoom {
			return d.ClaudeNew
		}
		return d.ClaudeAdmin
	case "codex":
		return d.Codex
	case "agy":
		return d.Agy
	}
	return ""
}

// claudeFamily is the family word of a Claude model id or alias.
func claudeFamily(model string) string {
	if !claudeModelRE.MatchString(model) {
		return ""
	}
	return strings.Split(strings.TrimPrefix(model, "claude-"), "-")[0]
}

// modelRank is 3 for the provider's top model, 2 for mid, 1 for small, and 0
// for a model no tier names. A Claude model counts by its family, so an alias
// ("opus") or another version of a tier's family has that tier's rank.
func modelRank(provider, model, mid string, t ModelTiers) int {
	if model == "" {
		return 0
	}
	top, small := t.of(provider)
	same := func(a string) bool { return a != "" && a == model }
	if provider == "claude" {
		if f := claudeFamily(model); f != "" {
			same = func(a string) bool { return claudeFamily(a) == f }
		}
	}
	switch {
	case same(top):
		return 3
	case same(mid):
		return 2
	case same(small):
		return 1
	}
	return 0
}

// tierTable is the three tiers of each provider, as GET /models shows them.
func tierTable(p Policy, userRoom bool) fiber.Map {
	out := fiber.Map{}
	for _, prov := range []string{"claude", "codex", "agy"} {
		top, small := p.Tiers.of(prov)
		out[prov] = fiber.Map{"top": top, "mid": p.Defaults.midFor(prov, userRoom), "small": small}
	}
	return out
}

// SetModelTiers validates and stores the top and small models.
func (s *Service) SetModelTiers(t ModelTiers) (Policy, error) {
	for i, v := range t.fields() {
		*v = strings.TrimSpace(*v)
		provider := []string{"claude", "codex", "agy"}[i/2]
		if *v == "" && provider != "claude" {
			continue // not chosen
		}
		if err := s.validateModel(provider, *v); err != nil {
			return Policy{}, err
		}
	}
	policyMu.Lock()
	p := s.LoadPolicy()
	now := time.Now().UTC()
	p.Tiers, p.ChangedAt = t, &now
	err := s.savePolicy(p)
	policyMu.Unlock()
	if err == nil {
		s.writeRoomModel(p.Defaults.ClaudeNew, p.Defaults)
	}
	return p, err
}

func (s *Service) handleSetModelTiers(c fiber.Ctx) error {
	if identity(c).Role != RoleAdmin {
		return c.Status(fiber.StatusForbidden).JSON(failEnv("AIAGENT_ADMIN_ONLY", "ต้องใช้ token ของ admin"))
	}
	var t ModelTiers
	if err := c.Bind().Body(&t); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(failEnv("AIAGENT_BAD_REQUEST", "ข้อมูลที่ส่งมาไม่ใช่ JSON ที่ถูกต้อง"))
	}
	return s.mutate(c, "aiagent.modelTiers", append([]string{}, t.ClaudeTop, t.ClaudeSmall, t.CodexTop, t.CodexSmall, t.AgyTop, t.AgySmall), func() (any, error) {
		p, err := s.SetModelTiers(t)
		return fiber.Map{"policy": p}, err
	})
}
