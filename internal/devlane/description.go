package devlane

import (
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/venkata91/agent-kernel/internal/lane"
	"github.com/venkata91/agent-kernel/internal/store"
)

const (
	PRTitleCap = 256
	PRBodyCap  = 65536
)

// DescriptionReject runs before checks, review and delivery. A follow-up
// without metadata leaves the existing PR alone.
func DescriptionReject(l *store.Lane) Reject {
	if modeOf(l) != DeliverPR || (l.Pack != "" && l.Pack != lane.KindDev) {
		return Reject{}
	}
	if l.PRURL != "" && l.PRTitle == nil && l.PRBody == nil {
		return Reject{}
	}
	var reasons []string
	if l.PRTitle == nil || strings.TrimSpace(*l.PRTitle) == "" {
		reasons = append(reasons, "pr_title is empty")
	} else if utf8.RuneCountInString(*l.PRTitle) > PRTitleCap {
		reasons = append(reasons, fmt.Sprintf("pr_title exceeds the %d-character cap", PRTitleCap))
	}
	if l.PRBody == nil || strings.TrimSpace(*l.PRBody) == "" {
		reasons = append(reasons, "pr_body is empty")
	}
	if l.PRTitle != nil {
		reasons = append(reasons, internalDescriptionReasons(l, "pr_title", *l.PRTitle)...)
	}
	if l.PRBody != nil {
		reasons = append(reasons, internalDescriptionReasons(l, "pr_body", *l.PRBody)...)
	}
	bodyForWriting := l.PRBody
	template, err := readPRTemplate(l.Worktree)
	if err != nil {
		log.Printf("lane %s: skipping PR template check: %v", l.ID, err)
	} else if template != nil && l.PRBody != nil {
		text, parseErr := prTemplateWritingText(*template, *l.PRBody)
		if parseErr != nil {
			return descriptionReject(append(reasons, parseErr.Error()))
		}
		bodyForWriting = &text
	}
	for _, field := range []struct {
		name string
		text *string
	}{{"pr_title", l.PRTitle}, {"pr_body", bodyForWriting}} {
		if field.text != nil {
			reasons = append(reasons, writingReasons(field.name, *field.text)...)
		}
	}
	if l.PRBody != nil && utf8.RuneCountInString(*l.PRBody) > PRBodyCap {
		reasons = append(reasons, fmt.Sprintf("pr_body exceeds the %d-character cap", PRBodyCap))
	}
	if err == nil && template != nil && l.PRBody != nil {
		reasons = append(reasons, prTemplateReasons(*template, *l.PRBody)...)
	}
	return descriptionReject(reasons)
}

func descriptionReject(reasons []string) Reject {
	if len(reasons) == 0 {
		return Reject{}
	}
	return Reject{Feedback: "PR description check failed:\n- " + strings.Join(reasons, "\n- ") +
		"\nRewrite pr_title and pr_body, then report complete again.", Reason: "PR description check failed"}
}

// writingReasons is what text, reviewer-facing as name, breaks of the
// writing rules the kernel checks: no em-dash, and no semicolon in prose.
func writingReasons(name, text string) []string {
	var reasons []string
	if strings.ContainsRune(text, '\u2014') {
		reasons = append(reasons, name+" contains an em-dash (U+2014)")
	}
	semicolon, err := proseSemicolon(text)
	if err != nil {
		reasons = append(reasons, name+": "+err.Error())
	} else if semicolon {
		reasons = append(reasons, name+" contains a semicolon in prose")
	}
	return reasons
}

func proseSemicolon(text string) (bool, error) {
	prose, err := markdownProse(text)
	return strings.Contains(prose, ";"), err
}

func markdownLines(text string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
}
