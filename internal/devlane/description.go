package devlane

import (
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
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
		reasons = append(reasons, internalDescriptionReasons(l, "pr_title", *l.PRTitle, nil)...)
	}
	bodyForWriting := l.PRBody
	var requiredHeadings []string
	template, err := readPRTemplate(l.Worktree)
	if err != nil {
		log.Printf("lane %s: skipping PR template check: %v", l.ID, err)
	} else if template != nil && l.PRBody != nil {
		var parseErr error
		requiredHeadings, parseErr = prTemplateRequiredHeadings(*template)
		if parseErr != nil {
			return descriptionReject(append(reasons, parseErr.Error()))
		}
		text, parseErr := prTemplateWritingText(requiredHeadings, *l.PRBody)
		if parseErr != nil {
			return descriptionReject(append(reasons, parseErr.Error()))
		}
		bodyForWriting = &text
	}
	if l.PRBody != nil {
		reasons = append(reasons, internalDescriptionReasons(l, "pr_body", *l.PRBody, requiredHeadings)...)
	}
	for _, field := range []struct {
		name string
		text *string
	}{{"pr_title", l.PRTitle}, {"pr_body", bodyForWriting}} {
		if field.text == nil {
			continue
		}
		if strings.ContainsRune(*field.text, '\u2014') {
			reasons = append(reasons, field.name+" contains an em-dash (U+2014)")
		}
		semicolon, parseErr := proseSemicolon(*field.text)
		if parseErr != nil {
			reasons = append(reasons, field.name+": "+parseErr.Error())
		} else if semicolon {
			reasons = append(reasons, field.name+" contains a semicolon in prose")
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

func proseSemicolon(text string) (bool, error) {
	prose, err := markdownProse(text)
	return strings.Contains(prose, ";"), err
}

func markdownLines(text string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
}

// ReplyReasons applies the PR description's writing and internal-content
// checks to a review thread reply, which posts under the same account.
func ReplyReasons(l *store.Lane, field, reply string) []string {
	var reasons []string
	if strings.ContainsRune(reply, '\u2014') {
		reasons = append(reasons, field+" contains an em-dash (U+2014)")
	}
	semicolon, err := proseSemicolon(reply)
	if err != nil {
		reasons = append(reasons, field+": "+err.Error())
	} else if semicolon {
		reasons = append(reasons, field+" contains a semicolon in prose")
	}
	return append(reasons, internalDescriptionReasons(l, field, reply, nil)...)
}
