package memory

import (
	"strings"
	"unicode"
)

// SummaryLen is about how many characters Summary keeps.
const SummaryLen = 100

// abbreviations end in a period that doesn't end a sentence.
var abbreviations = []string{"e.g.", "i.e.", "vs.", "cf."}

// Summary is a note's or todo's one-line summary, shown next to its id so
// the user never has to look the id up: its first sentence, cut at a word
// boundary with an ellipsis when that is longer than SummaryLen characters.
func Summary(text string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	r = r[:sentenceEnd(r)]
	if len(r) <= SummaryLen {
		return string(r)
	}
	cut := SummaryLen
	if i := lastSpace(r[:SummaryLen+1]); i > 0 {
		cut = i
	}
	return strings.TrimRightFunc(string(r[:cut]), func(c rune) bool {
		return unicode.IsSpace(c) || strings.ContainsRune(",;:-", c)
	}) + "…"
}

// sentenceEnd is the length of r's first sentence: up to a '.', '!' or '?'
// and any closing brackets or quotes after it, followed by a space.
func sentenceEnd(r []rune) int {
	for i, c := range r {
		if c != '.' && c != '!' && c != '?' {
			continue
		}
		j := i + 1
		for j < len(r) && strings.ContainsRune(`)]"'`, r[j]) {
			j++
		}
		if j < len(r) && r[j] != ' ' {
			continue
		}
		if c == '.' && abbreviation(r[:i+1]) {
			continue
		}
		return j
	}
	return len(r)
}

// abbreviation says whether the word r ends with is one whose period
// doesn't end a sentence.
func abbreviation(r []rune) bool {
	word := strings.ToLower(strings.TrimLeft(string(r[lastSpace(r)+1:]), `(["'`))
	for _, a := range abbreviations {
		if word == a {
			return true
		}
	}
	return false
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' {
			return i
		}
	}
	return -1
}
