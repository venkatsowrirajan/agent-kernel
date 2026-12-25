package devlane

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/yuin/goldmark/ast"
)

var (
	descriptionLaneID = regexp.MustCompile(`(?i)\bl[0-9a-f]{6}(?:-[rj][0-9]+)*\b`)
	descriptionBranch = regexp.MustCompile(`\bak/[A-Za-z0-9._/-]+`)
	descriptionStatus = regexp.MustCompile(`(?mi)\bcommitted[ \t]+[0-9a-f]{7,40}[ \t]+on\b|\bworktree[ \t]+is[ \t]+clean\b|\bnothing[ \t]+pushed\b|^[ \t]*PR[ \t]+(?:title|description):|\bopened by agent-kernel\b`)
)

// internalDescriptionReasons finds internal agent content in a Markdown body
// or reply outside its code. When the Markdown can't be parsed, the writing
// check reports the error, and all of input counts as prose here.
func internalDescriptionReasons(l *store.Lane, field, input string, requiredHeadings []string) []string {
	prose, headings, err := markdownDescription(input)
	if err != nil {
		prose, headings = input, nil
	}
	return internalProseReasons(l, field, prose, headings, requiredHeadings)
}

// internalTitleReasons is internalDescriptionReasons for a title, which GitHub
// renders as one line of text with inline code: a leading fence or indent
// hides nothing, and only a leading # makes a heading.
func internalTitleReasons(l *store.Lane, title string) []string {
	prose := withoutInlineCode(title)
	var headings []string
	if trimmed := strings.TrimLeft(prose, " "); len(prose)-len(trimmed) <= 3 && strings.HasPrefix(trimmed, "#") {
		if _, h, err := markdownDescription(trimmed); err == nil {
			headings = h
		}
	}
	return internalProseReasons(l, "pr_title", prose, headings, nil)
}

func internalProseReasons(l *store.Lane, field, prose string, headings, requiredHeadings []string) []string {
	var reasons []string
	hasID := descriptionLaneID.MatchString(prose)
	if l.ID != "" {
		hasID = hasID || regexp.MustCompile(`\b`+regexp.QuoteMeta(l.ID)+`\b`).MatchString(prose)
	}
	if hasID {
		reasons = append(reasons, field+" contains an internal lane ID")
	}
	adopted := DecodeFollowSeen(l.FollowSeen).Adopted
	// An adopted lane keeps the user's own branch, which is public on the PR
	// and may be a plain word like "fix", so only the ak/ pattern applies.
	if descriptionBranch.MatchString(prose) || (!adopted && containsBranch(prose, l.Branch)) {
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
	if adopted {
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

// containsBranch reports whether branch appears in prose as a whole token,
// not inside a longer word or name. A '.' or '/' right after it still ends
// the token when nothing name-like follows, as at the end of a sentence.
func containsBranch(prose, branch string) bool {
	if branch == "" {
		return false
	}
	nameRune := func(s string, last bool) bool {
		var r rune
		if last {
			r, _ = utf8.DecodeLastRuneInString(s)
		} else {
			r, _ = utf8.DecodeRuneInString(s)
		}
		return s != "" && (unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune("._/-", r))
	}
	for i := 0; ; {
		j := strings.Index(prose[i:], branch)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(branch)
		rest := prose[end:]
		if rest != "" && strings.ContainsRune("./", rune(rest[0])) {
			rest = rest[1:]
		}
		if !nameRune(prose[:start], true) && !nameRune(rest, false) {
			return true
		}
		i = start + 1
	}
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
