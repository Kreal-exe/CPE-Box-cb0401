package main

import (
	"strings"
	"testing"
)

func TestRebootScheduleCronLines(t *testing.T) {
	s, err := rebootSchedule{Enabled: true, Rules: []rebootRule{
		{Time: "22:00", Days: []int{3}},
		{Time: "04:30", Days: []int{0, 1, 2, 3, 4, 5, 6}},
		{Time: "22:00", Days: []int{6, 3}}, // same time: merged into one line
	}}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	lines := s.cronLines()
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d: %q", len(lines), lines)
	}
	if !strings.HasPrefix(lines[0], "30 4 * * * ") {
		t.Errorf("daily rule: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "0 22 * * 3,6 ") {
		t.Errorf("merged rule: %q", lines[1])
	}
	for _, l := range lines {
		if !strings.HasSuffix(l, rebootCronTag) || !strings.Contains(l, "-ge 900") || strings.Contains(l, "%") {
			t.Errorf("bad line %q", l)
		}
	}

	off := s
	off.Enabled = false
	if n := len(off.cronLines()); n != 0 {
		t.Errorf("disabled schedule wrote %d lines", n)
	}
}

func TestRebootScheduleValidation(t *testing.T) {
	bad := []rebootSchedule{
		{Enabled: true},
		{Enabled: true, Rules: []rebootRule{{Time: "24:00", Days: []int{1}}}},
		{Enabled: true, Rules: []rebootRule{{Time: "7:00", Days: []int{1}}}},
		{Enabled: true, Rules: []rebootRule{{Time: "07:00; reboot", Days: []int{1}}}},
		{Enabled: true, Rules: []rebootRule{{Time: "07:00", Days: []int{7}}}},
		{Enabled: true, Rules: []rebootRule{{Time: "07:00"}}},
	}
	for i, s := range bad {
		if _, err := s.normalize(); err == nil {
			t.Errorf("case %d: accepted %+v", i, s)
		}
	}
	// switched off with no rules is fine - that's "clear the schedule"
	if _, err := (rebootSchedule{}).normalize(); err != nil {
		t.Errorf("empty disabled schedule: %v", err)
	}
}
