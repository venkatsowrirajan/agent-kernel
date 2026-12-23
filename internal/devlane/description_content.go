package devlane

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/yuin/goldmark/ast"
)

var (
	descriptionLaneID = regexp.MustCompile(`(?i)\bl[0-9a-f]{6}(?:-[rj][0-9]+)*\b`)
	descriptionBranch = regexp.MustCompile(`\bak/[A-Za-z0-9._/-]+`)
	descriptionStatus = regexp.MustCompile(`(?mi)\bcommitted[ \t]+[0-9a-f]{7,40}[ \t]+on\b|\bworktree[ \t]+is[ \t]+clean\b|\bnothing[ \t]+pushed\b|^[ \t]*PR[ \t]+(?:title|description):|\bopened by agent-kernel\b`)
)

func internalDescriptionReasons(l *store.Lane, field, input string, requiredHeadings []string) []string {
	prose, headings, err := markdownDescription(input)
	if err != nil {
		return []string{field + ": " + err.Error()}
	}
	var reasons []string
	hasID := descriptionLaneID.MatchString(prose)
	if l.ID != "" {
		hasID = hasID || regexp.MustCompile(`\b`+regexp.QuoteMeta(l.ID)+`\b`).MatchString(prose)
	}
	if hasID {
		reasons = append(reasons, field+" contains an internal lane ID")
	}
	if descriptionBranch.MatchString(prose) || (l.Branch != "" && strings.Contains(prose, l.Branch)) {
		reasons = append(reasons, field+" contains an internal branch name")
	}
	if l.Worktree != "" && strings.Contains(prose, l.Worktree) {
		reasons = append(reasons, field+" contains the internal worktree path")
	}
	for _, heading := range headings {
		if (strings.EqualFold(heading, "Task") || strings.EqualFold(heading, "Brief")) &&
			!slices.Contains(requiredHeadings, heading) {
			reasons = append(reasons, field+" contains a Task or Brief heading")
			break
		}
	}
	if descriptionStatus.MatchString(prose) {
		reasons = append(reasons, field+" contains internal status-note phrasing")
	}
	words := descriptionWords(prose)
	summary := descriptionWords(l.Summary)
	if len(summary) > 0 {
		matches, err := descriptionIsSummary(prose, summary)
		if err != nil {
			reasons = append(reasons, field+": "+err.Error())
		} else if matches {
			reasons = append(reasons, field+" contains the worker's completion summary")
		}
	}
	if DecodeFollowSeen(l.FollowSeen).Adopted {
		return reasons
	}
	task := descriptionWords(l.Task)
	const copiedWords = 12
	runs := make(map[string]bool)
	for i := 0; i+copiedWords <= len(task); i++ {
		runs[strings.Join(task[i:i+copiedWords], " ")] = true
	}
	for i := 0; i+copiedWords <= len(words); i++ {
		if runs[strings.Join(words[i:i+copiedWords], " ")] {
			reasons = append(reasons, field+" contains copied task text (12 or more consecutive words)")
			break
		}
	}
	return reasons
}

func descriptionWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

func descriptionIsSummary(prose string, summary []string) (bool, error) {
	source := []byte(prose)
	doc, err := parseMarkdown(source, markdownParser())
	if err != nil {
		return false, err
	}
	err = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := node.(*ast.Heading); ok && entering {
			for i := 0; i < node.Lines().Len(); i++ {
				span := node.Lines().At(i)
				clear(source[span.Start:span.Stop])
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return slices.Equal(descriptionWords(string(source)), summary), err
}
