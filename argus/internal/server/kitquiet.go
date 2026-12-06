// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 g-guglielmi

package server

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"argus/internal/settings"
	"argus/internal/store"
	"argus/internal/zabbix"
)

// A field kit gone quiet (DESIGN 18). A kit's not reporting doesn't alert by itself: it may be in its
// bag. Two silences are faults all the same, and alert like any probe's:
//
//   - it went quiet for a reboot and hasn't come back: in its reboot window with a reboot pending, for
//     a Reboot now it was handed, or after its host said it was rebooting. A Raspberry Pi that patched
//     itself and never booted again was found by chance on the Probes page two days later;
//   - Argus still hears it check in, but its probe sends Zabbix nothing: the kit is on a network and
//     its probe is broken.
//
// Any other silence of 15 minutes is told once as a system notice ("Field kit X went quiet"), with an
// all-clear when it is back: unplugged on purpose it is noise to ignore, a power cut at the site or a
// dead SD card is news the same day.

const (
	// kitQuietAfter is how long a kit has to be silent before its silence counts: a reboot takes a
	// Pi a minute or two.
	kitQuietAfter = 15 * 60
	// kitHeardWithin: a kit that checked in this recently is on a network. With its probe down only
	// its updater checks in, every 5 minutes.
	kitHeardWithin = 7 * 60
	// kitStuckAfter is how long its probe's not reporting has to last while the kit checks in before it
	// alerts: right after a reboot the check-ins come back a little before Zabbix's data does.
	kitStuckAfter = 10 * 60
	// kitNoticeFor: a kit quiet longer than this when Argus first sees it (one away since before this
	// existed) is old news, not told.
	kitNoticeFor = 24 * 3600
)

// kitState is what the notifier needs about one field kit: its name, when Argus last heard from it,
// and the reboot it went quiet in ("" when none).
type kitState struct {
	name   string
	last   int64
	reboot string
}

// alertWhy says why the kit's not reporting alerts, "" when it doesn't (the kit is away, as far as
// Argus can tell). problemClock is when the problem opened.
func (k kitState) alertWhy(problemClock, now int64) string {
	if k.last > 0 && now-k.last <= kitHeardWithin {
		if now-problemClock >= kitStuckAfter {
			return "the field kit still checks in to Argus, so it is on a network, but its probe sends Zabbix nothing"
		}
		return ""
	}
	if k.reboot != "" && k.last > 0 && now-k.last >= kitQuietAfter {
		return "it went quiet " + k.reboot + " and hasn't come back"
	}
	return ""
}

// kitReboot says which reboot a kit went quiet in, "" when none: last is its last check-in, fleet the
// fleet's probe window, loc the core's clock (the windows read on it).
func kitReboot(ag store.ProbeAgent, h store.ProbeHost, fleet rebootWindow, loc *time.Location, last int64) string {
	if last <= 0 {
		return ""
	}
	at := func(t int64) string { return time.Unix(t, 0).In(loc).Format("15:04") }
	// A Reboot now it was handed (kept until a report settles it, which a kit that never came back
	// doesn't send).
	var q probeHostReq
	if h.Req != "" && json.Unmarshal([]byte(h.Req), &q) == nil && q.Kind == "reboot" && q.Sent > 0 &&
		last >= q.Sent-60 && last <= q.Sent+10*60 {
		return "for the Reboot now asked at " + at(q.At)
	}
	// Its host said it was rebooting (reported only when it got to send one more report).
	a := parseProbeHostActions(h.Actions)
	if r := a.Reboot; r != nil && r.State == "rebooting" && r.At > a.BootedAt && r.At >= last-10*60 && r.At <= last+2*60 {
		return "rebooting at " + at(r.At)
	}
	// Its reboot window, with a reboot pending at its last report: the host reboots within ten minutes
	// of the window's time, and checks in every minute until it does.
	if ag.OSReportedAt == 0 || !ag.RebootRequired {
		return ""
	}
	w := fleet
	if own := ownProbeWindow(h.Window); own != nil {
		w = *own
	}
	if w.Mode != "auto" {
		return ""
	}
	t := time.Unix(last, 0).In(loc)
	for d := -1; d <= 1; d++ {
		day := t.AddDate(0, 0, d)
		start := time.Date(day.Year(), day.Month(), day.Day(), w.Hour, w.Minute, 0, 0, loc)
		if w.Weekday != everyDay && int(start.Weekday()) != w.Weekday {
			continue
		}
		if s := start.Unix(); last >= s-2*60 && last <= s+12*60 {
			return "in its reboot window (" + start.Format("15:04") + ") with a reboot pending"
		}
	}
	return ""
}

// clockZone is the zone the probes' reboot windows read on (the core's clock, coreClockTZ), for the
// notifier, which runs apart from the server: the notices loop keeps it current.
var clockZone atomic.Value // string

func setClockZone(tz string) { clockZone.Store(tz) }

// windowClock is the core's clock: the zone the notices loop last saw, else Argus's own.
func windowClock(mgr *settings.Manager) *time.Location {
	if tz, _ := clockZone.Load().(string); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return mgr.Location()
}

// kitStates are the field kits, by their Probe host's id. Nothing when there is no kit (no extra call).
func kitStates(ctx context.Context, st *store.Store, zbx *zabbix.Client, m masterSet, loc *time.Location) map[string]kitState {
	kits, err := st.ProbeKits(ctx)
	if err != nil || len(kits) == 0 {
		return nil
	}
	proxies, err := zbx.Proxies(ctx)
	if err != nil {
		return nil
	}
	agents, _ := st.ProbeAgents(ctx)
	hosts, _ := st.ProbeHosts(ctx)
	fleet := loadProbeWindowFrom(ctx, st)
	out := map[string]kitState{}
	for _, p := range proxies {
		hostID, ok := m.probeHost[p.ProxyID]
		if !ok || !kits[p.Name] {
			continue
		}
		ag := agents[p.Name]
		k := kitState{name: p.Name, last: ag.LastCheckin}
		k.reboot = kitReboot(ag, hosts[p.Name], fleet, loc, k.last)
		out[hostID] = k
	}
	return out
}

// kitQuietNotices: a field kit silent for 15 minutes that isn't a missed reboot (that one alerts), told
// once with an all-clear when it is back.
func (s *Server) kitQuietNotices(ctx context.Context, agents map[string]store.ProbeAgent, loc *time.Location, now int64) []notice {
	kits, err := s.st.ProbeKits(ctx)
	if err != nil || len(kits) == 0 {
		return nil
	}
	hosts, _ := s.st.ProbeHosts(ctx)
	fleet := loadProbeWindowFrom(ctx, s.st)
	var out []notice
	for name := range kits {
		ag, ok := agents[name]
		if !ok {
			continue
		}
		if n, ok := kitQuietNotice(name, ag, hosts[name], fleet, loc, now); ok {
			out = append(out, n)
		}
	}
	return out
}

// kitQuietNotice is one kit's notice, ok false while it isn't quiet or its silence alerts instead.
func kitQuietNotice(name string, ag store.ProbeAgent, h store.ProbeHost, fleet rebootWindow, loc *time.Location, now int64) (notice, bool) {
	if ag.LastCheckin <= 0 || now-ag.LastCheckin < kitQuietAfter || kitReboot(ag, h, fleet, loc, ag.LastCheckin) != "" {
		return notice{}, false
	}
	site := probeSite(name)
	return notice{
		level: noticeWarning, key: "kit-quiet:" + name, title: "Field kit " + site + " went quiet",
		detail: "Argus last heard from it at " + time.Unix(ag.LastCheckin, 0).In(loc).Format("Jan 2, 15:04") + ". " +
			"If you unplugged it, there is nothing to do: it reports again once it is on a network. If not, it may have lost its power or its network.",
		host: "Probe " + site, site: site, view: "probes",
		cleared: "Field kit " + site + " is back",
		// One quiet since before Argus looked (away since before this existed) still holds, so its
		// all-clear stays right, but it isn't told.
		silent: now-ag.LastCheckin > kitNoticeFor,
	}, true
}
