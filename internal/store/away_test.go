package store

import (
	"strings"
	"testing"
)

func TestAwayActionRequiresContextualQuote(t *testing.T) {
	for _, tc := range []struct {
		name, quote string
		valid       bool
	}{
		{"missing", "", false},
		{"blank", " ", false},
		{"one character", "e", false},
		{"fragment", "once", false},
		{"multibyte fragment", "\u518d\u8bd5\u4e00", false},
		{"invented", "Retry every failed lane.", false},
		{"short whole line", "Use hi.", true},
		{"verbatim whitespace", "  Use hi.  ", true},
		{"sentence within a line", "Retry flaky tests once.", true},
		{"multibyte whole line", "\u518d\u8bd5\u4e00\u6b21\u3002", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t)
			p := Presence{Mode: Away, Since: 100,
				Instructions: "  Use hi.  \nRetry flaky tests once. Redrive after gh recovers.\n\u518d\u8bd5\u4e00\u6b21\u3002"}
			if err := StartAway(s.DB, &p); err != nil {
				t.Fatal(err)
			}
			if err := SetPresence(s.DB, p); err != nil {
				t.Fatal(err)
			}
			count := 0
			err := RecordAwayAction(s.DB, 110, AwayAction{Action: "Answered the worker.", Mandate: tc.quote})
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				count++
			} else if err == nil {
				t.Error("quote accepted")
			} else {
				if !strings.Contains(err.Error(), "whole line or at least 8 characters") {
					t.Errorf("missing quote guidance: %v", err)
				}
				if !strings.Contains(err.Error(), "if the user is back, call set_mode present first") {
					t.Errorf("missing return guidance: %v", err)
				}
			}
			actions, err := AwayActions(s.DB, 0, 0, 120)
			if err != nil {
				t.Fatal(err)
			}
			if len(actions) != count {
				t.Fatalf("refused quote changed the action log: %+v", actions)
			}
			if tc.valid && actions[len(actions)-1].Mandate != tc.quote {
				t.Errorf("quote was not stored verbatim: %+v", actions)
			}
		})
	}
}

func TestAwayPresetSurvivesReopen(t *testing.T) {
	path := closed(t)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := Presence{Mode: Away, Since: 100, Preset: PresetDecide}
	if err := StartAway(s.DB, &p); err != nil {
		t.Fatal(err)
	}
	if err := SetPresence(s.DB, p); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := GetPresence(s.DB, 0)
	if err != nil || got.Preset != PresetDecide {
		t.Fatalf("presence after reopen: %+v, %v", got, err)
	}
	ms, err := AwayMandates(s.DB, 0, 0, 200)
	if err != nil || len(ms) != 1 || ms[0].Preset != PresetDecide {
		t.Fatalf("mandates: %+v, %v", ms, err)
	}
}

func TestAwayJudgementCalls(t *testing.T) {
	quote := "Answer worker questions and ask_user findings with your best judgement"
	for _, tc := range []struct {
		name, preset, words, quote, question, reason string
		valid                                        bool
	}{
		{"preset quote", PresetMergeApproved, "", "every merge gate holds.", "", "", true},
		{"decide call", PresetDecide, "", quote, "Rename the flag?", "Matches the existing -note flag.", true},
		{"decide call with words", PresetDecide, "Retry flaky lanes once.", quote, "Q?", "R.", true},
		{"no preset", "", "Answer anything.", "Answer anything.", "Q?", "R.", false},
		{"merge-approved", PresetMergeApproved, "", "every merge gate holds.", "Q?", "R.", false},
		{"missing reason", PresetDecide, "", quote, "Q?", "", false},
		{"missing question", PresetDecide, "", quote, "", "R.", false},
		{"two-line reason", PresetDecide, "", quote, "Q?", "R.\nnext: discard", false},
		{"other preset's words", PresetMergeApproved, "", quote, "", "", false},
		{"hold sentence", PresetMergeApproved, "", "Hold every worker question, ask_user finding and ambiguous case for the user.", "", "", false},
		{"decide sentence without a call", PresetDecide, "", quote, "", "", false},
		{"merge sentence under decide", PresetDecide, "", "every merge gate holds.", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t)
			p := Presence{Mode: Away, Since: 100, Preset: tc.preset, Instructions: tc.words}
			if err := StartAway(s.DB, &p); err != nil {
				t.Fatal(err)
			}
			if err := SetPresence(s.DB, p); err != nil {
				t.Fatal(err)
			}
			err := RecordAwayAction(s.DB, 110, AwayAction{Action: "answer: yes", Mandate: tc.quote,
				Question: tc.question, Reason: tc.reason})
			if (err == nil) != tc.valid {
				t.Fatalf("valid %v, got %v", tc.valid, err)
			}
			actions, _ := AwayActions(s.DB, 0, 0, 120)
			if tc.valid && (len(actions) != 1 || actions[0].Question != tc.question || actions[0].Reason != tc.reason) {
				t.Fatalf("actions: %+v", actions)
			}
			if !tc.valid && len(actions) != 0 {
				t.Fatalf("refused call recorded: %+v", actions)
			}
		})
	}
}
