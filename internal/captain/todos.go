package captain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

type TodoAddArg struct {
	Text    string `json:"text" jsonschema:"the open work to keep"`
	Repo    string `json:"repo,omitempty" jsonschema:"local checkout path or known repo key; omit for cross-repo work"`
	Blocker string `json:"blocker,omitempty" jsonschema:"lane id, PR URL, or free text describing what this waits on"`
}

type TodoListArg struct {
	Repo      string `json:"repo,omitempty" jsonschema:"only todos for this checkout or known repo key"`
	All       bool   `json:"all,omitempty" jsonschema:"include completed todos"`
	Workspace string `json:"workspace,omitempty" jsonschema:"all for every workspace, or a workspace name. Default: the workspace this session serves (whoami), or every one when it serves none"`
}

type TodoDoneArg struct {
	ID int64 `json:"id" jsonschema:"todo id from list_todos"`
}

func (c *Service) todoRepo(repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return "", nil
	}
	canonical, err := store.MemoryRepo(c.S.DB, repo)
	if err != nil {
		return "", err
	}
	if ok, err := store.HasTodoRepo(c.S.DB, canonical); err != nil || ok {
		return canonical, err
	}
	return c.memoryRepo(repo)
}

func (c *Service) AddTodo(repo, text, blocker string) (string, error) {
	text, err := memory.CheckText(text)
	if err != nil {
		return "", err
	}
	blocker = strings.Join(strings.Fields(blocker), " ")
	if blocker != "" {
		if blocker, err = memory.CheckText(blocker); err != nil {
			return "", fmt.Errorf("blocker: %w", err)
		}
		blocker = normalizeTodoBlocker(blocker)
	}
	repo, err = c.todoRepo(repo)
	if err != nil {
		return "", err
	}
	id, err := store.AddTodo(c.S.DB, text, repo, blocker, c.boundID(), c.now())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("saved todo #%d: %s\n%s shows open work; no lane was started.", id, memory.Summary(text),
		c.tool("list_todos")), nil
}

// ListTodos lists the todos of workspace, as scope reads it.
func (c *Service) ListTodos(repo string, all bool, workspace string) (string, error) {
	sc, err := c.scope(workspace)
	if err != nil {
		return "", err
	}
	repo, err = c.todoRepo(repo)
	if err != nil {
		return "", err
	}
	items, err := store.ListTodos(c.S.DB, repo, sc.id, all)
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		if all {
			return "no captain todos.", nil
		}
		return "no open captain todos.", nil
	}
	return formatTodos(items, c.now()), nil
}

var todoPRRef = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]*)$`)

func normalizeTodoBlocker(blocker string) string {
	candidate := blocker
	if m := todoPRRef.FindStringSubmatch(blocker); m != nil {
		candidate = "https://github.com/" + m[1] + "/pull/" + m[2]
	}
	scheme, _, _ := strings.Cut(candidate, "://")
	if scheme != "https" && scheme != "http" {
		return blocker
	}
	if host, repo, n, err := devlane.ParsePRURL(candidate); err == nil {
		// Forge records keep https URLs, so an http blocker would never turn ready.
		return fmt.Sprintf("https://%s/%s/pull/%d", strings.ToLower(host), repo, n)
	}
	return blocker
}

func formatTodos(items []store.Todo, now int64) string {
	var b strings.Builder
	for _, item := range items {
		state := "waiting"
		switch {
		case item.DoneAt != 0:
			state = "done at " + clock(item.DoneAt, now)
		case item.Ready:
			state = "ready"
		case item.EndedWithoutLanding:
			state = "ended without landing"
		}
		fmt.Fprintf(&b, "- #%d (%s; created at %s)", item.ID, state, clock(item.CreatedAt, now))
		if item.Workspace != "" {
			fmt.Fprintf(&b, " workspace %s", item.Workspace)
		}
		if item.Repo != "" {
			fmt.Fprintf(&b, " repo %q", item.Repo)
		}
		fmt.Fprintf(&b, " %s\n", strings.ReplaceAll(item.Text, "\n", "\n  "))
		if item.Blocker != "" {
			fmt.Fprintf(&b, "  blocker: %s%s\n", strings.ReplaceAll(item.Blocker, "\n", "\n    "), blockerTodo(item))
		}
	}
	return b.String()
}

// blockerTodo is the one-line summary of the todo a blocker names, or "".
func blockerTodo(t store.Todo) string {
	if t.BlockerTodo == "" {
		return ""
	}
	return " (" + memory.Summary(t.BlockerTodo) + ")"
}

func (c *Service) DoneTodo(id int64) (string, error) {
	if id <= 0 {
		return "", errors.New("give a positive todo id from list_todos")
	}
	ws, text, err := store.GetTodo(c.S.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("no todo #%d: %s shows the saved todos", id, c.tool("list_todos"))
	}
	if err != nil {
		return "", err
	}
	if err := c.actsIn(ws, fmt.Sprintf("todo #%d", id), fmt.Sprintf("todo done %d", id)); err != nil {
		return "", err
	}
	if err := store.DoneTodo(c.S.DB, id, c.now()); err != nil {
		return "", err
	}
	return fmt.Sprintf("done todo #%d: %s\nkept in %s with all.", id, memory.Summary(text), c.tool("list_todos")), nil
}
