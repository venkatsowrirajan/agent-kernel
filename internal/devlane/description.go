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
	var bodyProse *string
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
		prose, parseErr := prTemplateWritingText(requiredHeadings, *l.PRBody)
		if parseErr != nil {
			return descriptionReject(append(reasons, parseErr.Error()))
		}
		bodyProse = &prose
	}
	if l.PRBody != nil {
		reasons = append(reasons, internalDescriptionReasons(l, "pr_body", *l.PRBody, requiredHeadings)...)
	}
	if l.PRTitle != nil {
		// GitHub shows a title as plain text with inline code, never blocks.
		reasons = append(reasons, proseReasons("pr_title", withoutInlineCode(*l.PRTitle))...)
	}
	if bodyProse != nil {
		reasons = append(reasons, proseReasons("pr_body", *bodyProse)...)
	} else if l.PRBody != nil {
		reasons = append(reasons, writingReasons("pr_body", *l.PRBody)...)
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

func markdownLines(text string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
}

// ReplyReasons applies the PR description's writing and internal-content
// checks to a review thread reply, which posts under the same account.
func ReplyReasons(l *store.Lane, field, reply string) []string {
	return append(writingReasons(field, reply), internalDescriptionReasons(l, field, reply, nil)...)
}

// writingReasons are the user's writing rules: no em-dash and no semicolon
// in prose. Inline code and fenced blocks are not prose, so quoted command
// output and code keep their punctuation.
func writingReasons(field, text string) []string {
	prose, err := markdownProse(text)
	return parsedWritingReasons(field, text, prose, err)
}

// parsedWritingReasons is writingReasons once text has been parsed into prose,
// or failed to parse with err.
func parsedWritingReasons(field, text, prose string, err error) []string {
	if err != nil {
		// Unparsed text has no known code, so all of it counts as prose.
		return append([]string{field + ": " + err.Error()}, proseReasons(field, text)...)
	}
	return proseReasons(field, prose)
}

// proseReasons applies the writing rules to text that is already prose.
func proseReasons(field, prose string) []string {
	var reasons []string
	if strings.ContainsRune(prose, '\u2014') {
		reasons = append(reasons, field+" contains an em-dash (U+2014) outside code")
	}
	if strings.Contains(prose, ";") {
		reasons = append(reasons, field+" contains a semicolon in prose")
	}
	return reasons
}

// withoutInlineCode blanks the inline code spans in text, as CommonMark reads
// them: a run of backticks opens a span that the next run of the same length
// closes, and a backslash escapes a backtick outside code.
func withoutInlineCode(text string) string {
	out := []byte(text)
	run := func(i int) int {
		n := 0
		for i+n < len(text) && text[i+n] == '`' {
			n++
		}
		return n
	}
	for i := 0; i < len(text); {
		if text[i] == '\\' && i+1 < len(text) {
			i += 2
			continue
		}
		if text[i] != '`' {
			i++
			continue
		}
		n := run(i)
		closeAt := -1
		for j := i + n; j < len(text); {
			if m := run(j); m > 0 {
				if m == n {
					closeAt = j
					break
				}
				j += m
				continue
			}
			j++
		}
		if closeAt < 0 {
			i += n
			continue
		}
		for k := i; k < closeAt+n; k++ {
			out[k] = ' '
		}
		i = closeAt + n
	}
	return string(out)
}
