// internal/world/guides.go
//
// The manuals and slide decks, as PDFs built from docs/guide and embedded with
// the page. The admin's are for the admin token only.
package world

import (
	"io/fs"
	"regexp"

	"github.com/gofiber/fiber/v3"
)

var guideRE = regexp.MustCompile(`^(user|admin)-(manual|slides)$`)

// handleSOWTemplate serves docs/SOW_TEMPLATE.md (the copy in web/docs, kept
// equal by a test) to any signed-in token.
func (s *Service) handleSOWTemplate(c fiber.Ctx) error {
	b, err := fs.ReadFile(uiFS, "docs/SOW_TEMPLATE.md")
	if err != nil {
		return hidden(c)
	}
	c.Set("Content-Type", "text/markdown; charset=utf-8")
	c.Set("Content-Disposition", `attachment; filename="SOW_TEMPLATE.md"`)
	c.Set("Cache-Control", "no-store")
	return c.Send(b)
}

func (s *Service) handleGuide(c fiber.Ctx) error {
	m := guideRE.FindStringSubmatch(c.Params("name"))
	if m == nil || (m[1] == "admin" && identity(c).Role != RoleAdmin) {
		return hidden(c)
	}
	b, err := fs.ReadFile(uiFS, "docs/"+m[0]+".pdf")
	if err != nil {
		return hidden(c)
	}
	c.Set("Content-Type", "application/pdf")
	c.Set("Content-Disposition", `attachment; filename="aiagent-`+m[0]+`.pdf"`)
	c.Set("Cache-Control", "no-store")
	return c.Send(b)
}
