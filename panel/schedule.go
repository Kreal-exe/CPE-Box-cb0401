package main

// Scheduled reboot. The panel runs on a computer that isn't always on, so the
// schedule lives on the router: one crontab line per distinct time, tagged so
// it can be found and replaced, plus a small JSON file with the rules the
// page shows (kept while the schedule is switched off, so turning it back on
// doesn't lose them). /etc/crontabs sits on the persistent /data partition,
// so both survive the reboots they cause.
//
// Times are in the router's own clock and timezone - that's what crond uses.
// The page shows the router's clock next to the rules so a wrong timezone is
// visible before it matters.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	rebootScheduleFile = devmonDir + "/reboot_schedule.json"
	crontabFile        = "/etc/crontabs/root"
	rebootCronTag      = "# cpebox-reboot"
	maxRebootRules     = 12
	// A reboot never fires while the router has been up for less than this,
	// so a clock that jumps after boot (NTP sync, timezone change) can't
	// turn one scheduled minute into a reboot loop.
	rebootMinUptimeSec = 900
)

var hhmmRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

type rebootRule struct {
	Time string `json:"time"` // "HH:MM", router local time
	Days []int  `json:"days"` // 0 = Sunday .. 6 = Saturday; all seven = every day
}

type rebootSchedule struct {
	Enabled bool         `json:"enabled"`
	Rules   []rebootRule `json:"rules"`
}

// normalize validates the rules and puts them in a stable form: days sorted
// and unique, duplicate rules merged away.
func (s rebootSchedule) normalize() (rebootSchedule, error) {
	out := rebootSchedule{Enabled: s.Enabled, Rules: []rebootRule{}}
	if len(s.Rules) > maxRebootRules {
		return out, routerErrf("At most %d reboot times", maxRebootRules)
	}
	seen := map[string]bool{}
	for i, r := range s.Rules {
		t := strings.TrimSpace(r.Time)
		if !hhmmRe.MatchString(t) {
			return out, routerErrf("Rule %d: time must be HH:MM (24-hour), got %q", i+1, r.Time)
		}
		days := map[int]bool{}
		for _, d := range r.Days {
			if d < 0 || d > 6 {
				return out, routerErrf("Rule %d: day must be 0 (Sunday) to 6 (Saturday)", i+1)
			}
			days[d] = true
		}
		if len(days) == 0 {
			return out, routerErrf("Rule %d (%s): pick at least one day", i+1, t)
		}
		list := make([]int, 0, len(days))
		for d := range days {
			list = append(list, d)
		}
		sort.Ints(list)
		key := t + fmt.Sprint(list)
		if seen[key] {
			continue
		}
		seen[key] = true
		out.Rules = append(out.Rules, rebootRule{Time: t, Days: list})
	}
	if out.Enabled && len(out.Rules) == 0 {
		return out, routerErrf("Add at least one reboot time, or switch the schedule off")
	}
	return out, nil
}

// cronLines turns the schedule into crontab lines. Rules at the same time
// share one line (their days merged), so two rules can never reboot the
// router twice in the same minute.
func (s rebootSchedule) cronLines() []string {
	if !s.Enabled {
		return nil
	}
	byTime := map[string]map[int]bool{}
	var times []string
	for _, r := range s.Rules {
		if byTime[r.Time] == nil {
			byTime[r.Time] = map[int]bool{}
			times = append(times, r.Time)
		}
		for _, d := range r.Days {
			byTime[r.Time][d] = true
		}
	}
	sort.Strings(times)
	lines := make([]string, 0, len(times))
	for _, t := range times {
		h, _ := strconv.Atoi(t[:2])
		m, _ := strconv.Atoi(t[3:])
		dow := "*"
		if len(byTime[t]) < 7 {
			var ds []string
			for d := 0; d <= 6; d++ {
				if byTime[t][d] {
					ds = append(ds, strconv.Itoa(d))
				}
			}
			dow = strings.Join(ds, ",")
		}
		lines = append(lines, fmt.Sprintf(
			`%d %d * * %s [ "$(cut -d. -f1 /proc/uptime)" -ge %d ] && { logger -t cpebox "scheduled reboot"; sync; reboot; } %s`,
			m, h, dow, rebootMinUptimeSec, rebootCronTag))
	}
	return lines
}

func getRebootSchedule() (map[string]any, error) {
	out, err := run(fmt.Sprintf(
		`cat %s 2>/dev/null; echo; echo ---; date '+%%Y-%%m-%%d %%H:%%M:%%S %%w %%z'; `+
			`(cat /etc/TZ 2>/dev/null || uci -q get system.@system[0].timezone) | head -1; `+
			`echo ---; (grep -c '%s$' %s 2>/dev/null || echo 0) | head -1; cut -d. -f1 /proc/uptime`,
		rebootScheduleFile, rebootCronTag, crontabFile), 10*time.Second)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(out, "---", 3)
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	sched := rebootSchedule{Rules: []rebootRule{}}
	if raw := strings.TrimSpace(parts[0]); raw != "" {
		_ = json.Unmarshal([]byte(raw), &sched)
		if sched.Rules == nil {
			sched.Rules = []rebootRule{}
		}
	}
	clock := strings.Fields(strings.TrimSpace(parts[1]))
	res := map[string]any{"enabled": sched.Enabled, "rules": sched.Rules}
	// "2026-11-28 21:43:05 6 +0300" then the TZ string on the next line
	if len(clock) >= 4 {
		res["now"] = clock[0] + " " + clock[1]
		res["weekday"], _ = strconv.Atoi(clock[2])
		res["utc_offset"] = clock[3]
		if len(clock) >= 5 {
			res["tz"] = clock[4]
		}
	}
	tail := strings.Fields(parts[2])
	if len(tail) >= 1 {
		n, _ := strconv.Atoi(tail[0])
		// The crontab really matches the saved rules - false means someone
		// edited it by hand or a write was cut short; the page says so.
		res["active"] = n == len(sched.cronLines())
	}
	if len(tail) >= 2 {
		res["uptime_sec"], _ = strconv.Atoi(tail[1])
	}
	res["min_uptime_sec"] = rebootMinUptimeSec
	return res, nil
}

func setRebootSchedule(in rebootSchedule) (map[string]any, error) {
	s, err := in.normalize()
	if err != nil {
		return nil, err
	}
	js, _ := json.Marshal(s)
	lines := s.cronLines()
	add := ""
	if len(lines) > 0 {
		add = fmt.Sprintf("echo %s | base64 -d >> $f.new || exit 4; ",
			base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n")+"\n")))
	}
	// run() treats exit 1 as success (grep finding nothing), so failures
	// exit 3/4. The crontab also carries the toolkit's own boot.sh line:
	// it's only replaced once every line that isn't ours made it into the
	// new copy, and rewritten in place (cat >, not mv) so it stays the same
	// file even if /etc/crontabs is a link into /data.
	cmd := fmt.Sprintf(`f=%[4]s; t='%[5]s$'; `+
		`mkdir -p %[1]s && echo %[2]s | base64 -d > %[3]s || exit 3; `+
		`touch $f && grep -v "$t" $f > $f.new; [ -f $f.new ] || exit 4; %[6]s`+
		`[ "$(grep -vc "$t" $f)" = "$(grep -vc "$t" $f.new)" ] || { rm -f $f.new; exit 4; }; `+
		`cat $f.new > $f || exit 4; rm -f $f.new; `+
		`/etc/init.d/cron restart >/dev/null 2>&1; exit 0`,
		devmonDir, base64.StdEncoding.EncodeToString(js), rebootScheduleFile,
		crontabFile, rebootCronTag, add)
	if _, err := run(cmd, 20*time.Second); err != nil {
		return nil, routerErrf("Couldn't save the reboot schedule on the router: %v", err)
	}
	return getRebootSchedule()
}

func handleRebootSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var body rebootSchedule
		decodeBody(r, &body)
		res, err := setRebootSchedule(body)
		invalidate("reboot-schedule")
		if err != nil {
			errResp(w, err)
			return
		}
		ok(w, res)
		return
	}
	res, err := cached("reboot-schedule", 20*time.Second, func() (any, error) { return getRebootSchedule() })
	if err != nil {
		errResp(w, err)
		return
	}
	ok(w, res)
}
