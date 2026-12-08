// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 g-guglielmi

package server

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"argus/internal/provision"
	"argus/internal/store"
)

// A kit's reboots, as the core works them out: the VM writes "rebooting" to a file but reports it
// only after it boots, so a kit that never comes back is known by its window and its pending reboot.
func TestKitReboot(t *testing.T) {
	loc := time.UTC
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, loc) // a Thursday
	at := func(h, m int) int64 { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).Unix() }
	pending := store.ProbeAgent{OSReportedAt: at(1, 0), RebootRequired: true}
	fleet := rebootWindow{Mode: "auto", Weekday: everyDay, Hour: 3}
	none := store.ProbeHost{}
	in := "in its reboot window (03:00) with a reboot pending"

	for _, c := range []struct {
		name string
		ag   store.ProbeAgent
		h    store.ProbeHost
		w    rebootWindow
		last int64
		want string
	}{
		{"quiet a few minutes into its window", pending, none, fleet, at(3, 4), in},
		{"its last check-in just before the window", pending, none, fleet, at(2, 59), in},
		{"quiet well before its window", pending, none, fleet, at(2, 50), ""},
		{"quiet after the window's slack", pending, none, fleet, at(3, 13), ""},
		{"no reboot pending", store.ProbeAgent{OSReportedAt: at(1, 0)}, none, fleet, at(3, 4), ""},
		{"no OS report (a Docker probe)", store.ProbeAgent{RebootRequired: true}, none, fleet, at(3, 4), ""},
		{"the fleet notifies only", pending, none, rebootWindow{Mode: "notify"}, at(3, 4), ""},
		{"its own window notifies only", pending, store.ProbeHost{Window: `{"mode":"notify"}`}, fleet, at(3, 4), ""},
		{"its own window, not the fleet's", pending, store.ProbeHost{Window: `{"mode":"auto","weekday":-1,"hour":5,"minute":30}`}, fleet, at(5, 33), "in its reboot window (05:30) with a reboot pending"},
		{"its window on another weekday", pending, none, rebootWindow{Mode: "auto", Weekday: 1, Hour: 3}, at(3, 4), ""},
		{"its window on this weekday", pending, none, rebootWindow{Mode: "auto", Weekday: 4, Hour: 3}, at(3, 4), in},
		{"a window just before midnight", pending, none, rebootWindow{Mode: "auto", Weekday: everyDay, Hour: 23, Minute: 55}, at(24, 3), "in its reboot window (23:55) with a reboot pending"},
		{"a Reboot now it was handed", store.ProbeAgent{}, store.ProbeHost{Req: `{"kind":"reboot","at":` + itoa64(at(14, 2)) + `,"sent":` + itoa64(at(14, 2)+20) + `}`}, fleet, at(14, 3), "for the Reboot now asked at 14:02"},
		{"a Reboot now not handed out yet", store.ProbeAgent{}, store.ProbeHost{Req: `{"kind":"reboot","at":` + itoa64(at(14, 2)) + `}`}, fleet, at(14, 3), ""},
		{"a Patch now", store.ProbeAgent{}, store.ProbeHost{Req: `{"kind":"patch","at":` + itoa64(at(14, 2)) + `,"sent":` + itoa64(at(14, 2)+20) + `}`}, fleet, at(14, 3), ""},
		{"its host said it was rebooting", store.ProbeAgent{}, store.ProbeHost{Actions: `{"booted_at":` + itoa64(at(9, 0)) + `,"reboot":{"state":"rebooting","at":` + itoa64(at(14, 10)) + `}}`}, fleet, at(14, 9), "rebooting at 14:10"},
		{"a reboot it came back from", store.ProbeAgent{}, store.ProbeHost{Actions: `{"booted_at":` + itoa64(at(14, 12)) + `,"reboot":{"state":"rebooting","at":` + itoa64(at(14, 10)) + `}}`}, fleet, at(14, 30), ""},
		{"never checked in", pending, none, fleet, 0, ""},
	} {
		if got := kitReboot(c.ag, c.h, c.w, loc, c.last); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// When a kit's not reporting alerts: quiet for a reboot it hasn't come back from (after 15 minutes),
// or its probe silent while the kit still checks in (after 10 minutes). Anything else is a kit away.
func TestKitAlertWhy(t *testing.T) {
	now := int64(1_800_000_000)
	reboot := "in its reboot window (03:00) with a reboot pending"
	for _, c := range []struct {
		name         string
		k            kitState
		problemClock int64
		want         string
	}{
		{"away, no reboot", kitState{last: now - 3600}, now - 3000, ""},
		{"quiet for a reboot, 20 minutes", kitState{last: now - 20*60, reboot: reboot}, now - 15*60, "it went quiet " + reboot + " and hasn't come back"},
		{"quiet for a reboot, 10 minutes (still booting)", kitState{last: now - 10*60, reboot: reboot}, now - 5*60, ""},
		{"checks in, its probe silent 15 minutes", kitState{last: now - 60}, now - 15*60, "the field kit still checks in to Argus, so it is on a network, but its probe sends Zabbix nothing"},
		{"its updater checked in 6 minutes ago", kitState{last: now - 6*60}, now - 15*60, "the field kit still checks in to Argus, so it is on a network, but its probe sends Zabbix nothing"},
		{"checks in, its probe silent 3 minutes (just booted)", kitState{last: now - 60}, now - 3*60, ""},
		{"never checked in", kitState{}, now - 3600, ""},
	} {
		if got := c.k.alertWhy(c.problemClock, now); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Any other silence of 15 minutes is one notice, with an all-clear; one quiet for days before Argus
// looked holds without being told.
func TestKitQuietNotice(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 3, 14, 40, 0, 0, loc).Unix()
	fleet := rebootWindow{Mode: "auto", Weekday: everyDay, Hour: 3}
	h := store.ProbeHost{}

	if _, ok := kitQuietNotice("proxy-kit1", store.ProbeAgent{LastCheckin: now - 10*60}, h, fleet, loc, now); ok {
		t.Fatal("told after 10 minutes")
	}
	if _, ok := kitQuietNotice("proxy-kit1", store.ProbeAgent{}, h, fleet, loc, now); ok {
		t.Fatal("told about a kit that never checked in")
	}
	n, ok := kitQuietNotice("proxy-kit1", store.ProbeAgent{LastCheckin: now - 20*60}, h, fleet, loc, now)
	if !ok || n.key != "kit-quiet:proxy-kit1" || n.title != "Field kit kit1 went quiet" || n.cleared != "Field kit kit1 is back" ||
		n.level != noticeWarning || n.site != "kit1" || n.silent || !strings.Contains(n.detail, "at Dec 3, 14:20.") {
		t.Fatalf("20 minutes quiet: ok %v, %+v", ok, n)
	}
	// Quiet in its reboot window with a reboot pending: that one alerts, no notice.
	inWindow := store.ProbeAgent{LastCheckin: time.Date(2026, 12, 3, 3, 2, 0, 0, loc).Unix(), OSReportedAt: now - 86400, RebootRequired: true}
	if _, ok := kitQuietNotice("proxy-kit1", inWindow, h, fleet, loc, now); ok {
		t.Fatal("a missed reboot was told as a notice too")
	}
	n, ok = kitQuietNotice("proxy-kit1", store.ProbeAgent{LastCheckin: now - 3*86400}, h, fleet, loc, now)
	if !ok || !n.silent {
		t.Fatalf("away for days: want a silent condition, ok %v, %+v", ok, n)
	}
}

// kitEnv is a notifier run over field kit proxy-kit1 (host 10 is its Probe host), whose probe sends
// Zabbix nothing (event k1, a nodata trigger), last heard from lastAgo seconds ago, with a reboot
// pending or not, and the fleet's window at its last check-in or not.
func kitEnv(t *testing.T, lastAgo, problemAgo int64, rebootPending, windowThen bool) *tickEnv {
	t.Helper()
	setClockZone("")
	now := time.Now().Unix()
	e := newTickEnv(t, "1", "1", []tickProblem{{event: "k1", name: "Probe is not reporting", itemID: "102", key: "argus.probe.report", sev: "4", clock: now - problemAgo}})
	e.kit = true
	e.expr["k1"] = "nodata(/adguard1/argus.probe.report,10m)=1"
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(e.st.SetDeviceClass(ctx, "10", provision.ClassProbe, "test"))
	must(e.st.UpsertProbeCredential(ctx, "proxy-kit1", "hash"))
	must(e.st.SetProbeKit(ctx, "proxy-kit1", true))
	must(e.st.SetProbeOSStatus(ctx, "proxy-kit1", 0, rebootPending, "DietPi 10.8"))
	last := now - lastAgo
	db, err := sql.Open("sqlite", e.dbPath)
	must(err)
	defer db.Close()
	_, err = db.ExecContext(ctx, `UPDATE probe_agents SET last_checkin=? WHERE proxy_name=?`, last, "proxy-kit1")
	must(err)
	if windowThen {
		w := time.Unix(last, 0).In(windowClock(e.mgr)).Add(-time.Minute)
		b, _ := json.Marshal(rebootWindow{Mode: "auto", Weekday: everyDay, Hour: w.Hour(), Minute: w.Minute()})
		must(e.st.MetaSet(ctx, probeRebootWindowKey, string(b)))
	} else {
		must(e.st.MetaSet(ctx, probeRebootWindowKey, `{"mode":"notify"}`))
	}
	return e
}

// The alert a kit's run sent ("" when none): its reading line, which carries why it alerts.
func kitAlertValue(t *testing.T, e *tickEnv) string {
	t.Helper()
	e.tick()
	e.tick()
	e.tick()
	if sent := e.sent(); len(sent) == 0 {
		return ""
	} else if strings.Join(sent, ",") != "k1" {
		t.Fatalf("sent %v", sent)
	}
	rows, _ := e.st.OutboxAll(t.Context())
	for _, o := range rows {
		if o.EventID == "k1" && o.Kind == "problem" {
			var ev struct{ Value string }
			_ = json.Unmarshal(o.Event, &ev)
			return ev.Value
		}
	}
	t.Fatal("k1 was sent but nothing is in the outbox")
	return ""
}

// Whole notifier passes over a field kit: away, it never alerts; quiet in its reboot window with a
// reboot pending, it alerts once it has been gone 15 minutes, and says why; checking in while its
// probe sends nothing, it alerts after 10 minutes.
func TestNotifierFieldKit(t *testing.T) {
	if v := kitAlertValue(t, kitEnv(t, 20*60, 15*60, false, false)); v != "" {
		t.Fatalf("a kit away alerted: %q", v)
	}
	if v := kitAlertValue(t, kitEnv(t, 20*60, 15*60, true, false)); v != "" {
		t.Fatalf("a kit with a reboot pending, quiet outside its window, alerted: %q", v)
	}
	if v := kitAlertValue(t, kitEnv(t, 20*60, 15*60, true, true)); !strings.HasPrefix(v, "it went quiet in its reboot window (") || !strings.HasSuffix(v, ") with a reboot pending and hasn't come back") {
		t.Fatalf("a kit that didn't come back from its reboot: want an alert saying so, got %q", v)
	}
	if v := kitAlertValue(t, kitEnv(t, 10*60, 5*60, true, true)); v != "" {
		t.Fatalf("a kit 10 minutes into its reboot alerted: %q", v)
	}
	if v := kitAlertValue(t, kitEnv(t, 30, 15*60, false, false)); !strings.Contains(v, "still checks in to Argus") {
		t.Fatalf("a kit checking in while its probe is silent: want an alert saying so, got %q", v)
	}
	if v := kitAlertValue(t, kitEnv(t, 30, 3*60, false, false)); v != "" {
		t.Fatalf("a kit just back from a reboot alerted: %q", v)
	}
}
