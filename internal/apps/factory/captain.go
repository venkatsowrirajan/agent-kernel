// Package factory is the software factory app (docs/design/kernel-app-split.md).
// It reaches the kernel only through internal/app. For now it holds the
// captain's skill tool, and the rest of the factory moves here with the
// later app-split steps.
package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// captainRoles are the roles whose skills the captain can load, in the order
// a skill two roles carry is taken from.
var captainRoles = []string{skills.RoleCaptain, skills.RoleReview}

// skillDescription is the skill tool's description. Skills it serves don't
// trigger from their own descriptions, so it says when to call it.
const skillDescription = "Lists and loads the pinned skills pack's captain and review skills (clarify, plan, to-tickets, review and the like). " +
	"These skills don't trigger on their own: when the user's request matches a workflow, list them, load the one that fits and follow it. " +
	"With no name it lists each skill with its description. A name loads that skill's SKILL.md, " +
	"and path loads a file under the skill's dir that SKILL.md refers to, such as references/questions.md."

const skillInput = `{"type":"object","properties":{` +
	`"name":{"type":"string","description":"The skill to load. Empty lists the skills."},` +
	`"path":{"type":"string","description":"A file under the skill's dir, relative to it, such as references/questions.md. Empty loads SKILL.md."}}}`

// Captain is the factory's part of the captain MCP server: the skill tool,
// which reads the pin from q and serves from its verified clone under home.
func Captain(q store.Q, home string) app.CaptainExtension {
	t := &skillTool{q: q, home: home, ready: map[string]bool{}}
	return app.CaptainExtension{App: "factory", Tools: []app.CaptainTool{{
		Name: "skill", Description: skillDescription, Input: json.RawMessage(skillInput), ReadOnly: true, Call: t.call,
	}}}
}

type skillTool struct {
	q    store.Q
	home string

	mu    sync.Mutex
	ready map[string]bool // pin versions whose clone Ensure has checked
}

func (t *skillTool) call(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct{ Name, Path string }
	if err := json.Unmarshal(args, &in); err != nil {
		return "", err
	}
	name, path := strings.TrimSpace(in.Name), strings.TrimSpace(in.Path)
	if name == "" && path != "" {
		return "", errors.New("path needs a skill name")
	}
	p, ok, err := skills.Current(t.q)
	if err != nil {
		return "", err
	}
	if !ok {
		return fmt.Sprintf("skills: no skills pack pinned, so there are no skills to load.\n"+
			"next: pin_skills TAG pins a tag of %s, when the user asks for it.\n", skills.DefaultRepo), nil
	}
	if err := t.ensure(ctx, p); err != nil {
		return "", err
	}
	roles, err := t.roles(p)
	if err != nil {
		return "", err
	}
	v := skills.Short(p.Version())
	if len(roles) == 0 {
		return fmt.Sprintf("skills %s has no captain or review role, so there are no skills to load.\n", v), nil
	}
	if name == "" {
		list, err := skills.ServeList(t.home, p, roles)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "skills %s, roles %s:\n", v, strings.Join(roles, " and "))
		for _, s := range list {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
		}
		b.WriteString("next: skill with a name loads its SKILL.md.\n")
		return b.String(), nil
	}
	body, err := skills.ServeFile(t.home, p, roles, name, path)
	if err != nil {
		return "", err
	}
	if path == "" {
		path = "SKILL.md"
	}
	return fmt.Sprintf("skill %s, %s, from skills %s:\n\n%s", name, path, v, body), nil
}

// ensure checks p's clone, cloning it again if it is gone, once per version
// for the life of the server, as ServeList and ServeFile expect.
func (t *skillTool) ensure(ctx context.Context, p skills.Pin) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ready[p.Version()] {
		return nil
	}
	if err := skills.Ensure(ctx, t.home, p); err != nil {
		return err
	}
	t.ready[p.Version()] = true
	return nil
}

// roles are the captain roles p's clone carries.
func (t *skillTool) roles(p skills.Pin) ([]string, error) {
	var out []string
	for _, r := range captainRoles {
		has, err := skills.HasRole(skills.Dir(t.home, p), r)
		if err != nil {
			return nil, err
		}
		if has {
			out = append(out, r)
		}
	}
	return out, nil
}
