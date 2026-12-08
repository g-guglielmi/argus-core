// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 g-guglielmi

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"argus/internal/buildinfo"
	"argus/internal/notify"
	"argus/internal/settings"
	"argus/internal/store"
	"argus/internal/testrestore"
)

// System notices: Argus's own news, as neutral [INFO] messages sent once each to the channels that
// have "System notices" switched on (off by default). Two shapes:
//
//   - a condition that holds for a while - an update available, a probe behind, pending OS updates,
//     a reboot needed, a channel that keeps failing - is told once it has held for its own minimum
//     time (so routine churn, like security updates the VMs apply by themselves within a day, stays
//     quiet), and again only after it cleared and came back. One that was told and whose ending is
//     news of its own (a probe reporting again, a channel delivering again, a backup that succeeded)
//     says so when it ends, as an all-clear in the same shape, with how long it held; one that ends
//     because someone acted on it (an update available, a probe behind) ends quietly, its outcome
//     told elsewhere;
//   - an event - a self-update finished or failed, a discovery scan finished - is told once. The
//     "updated to" events of one fleet update (every probe, or every updater, moving to the same
//     version within minutes of each other) are pooled: held for a few minutes after the first and
//     told as one message listing the probes, since a dozen identical successes is noise, not news.
//     A failure is never pooled.
//
// Most of these states are only read on request elsewhere (caches, the update-dir files, the probes'
// check-in rows), so one loop compares them against the ledger once a minute.

const (
	noticeInterval = time.Minute
	// Pending handed-out probe/updater updates: one not running this long after its hand-out failed
	// (the updater rolls back when the new container doesn't come up healthy).
	selfUpdateGrace = 20 * time.Minute

	noticeWatermarkScans = "notice_scan_watermark" // app_meta: newest discovery job completion already told
	noticeProbeVerPrefix = "notice_ver_probe:"     // app_meta: last seen probe version, per proxy
	noticeUpdVerPrefix   = "notice_ver_updater:"   // app_meta: last seen updater version, per proxy
	noticeProbePending   = "notice_pending_probe:" // app_meta: update handed out to a probe, "tag|unix"
	noticeUpdPending     = "notice_pending_updater:"
	noticeProbeFailed    = "notice_failed_probe:" // app_meta: a hand-out that didn't take, "tag|unix" (the Updates and Probes pages say so)
	noticeUpdFailed      = "notice_failed_updater:"
	noticePoolKey        = "notice_pool" // app_meta: the "updated to" events waiting to be told together (JSON)
	// noticePoolHold is how long after the first "updated to" of a fleet update the pool waits for
	// the others before telling them as one; a straggler after that starts a pool of its own.
	noticePoolHold = 5 * time.Minute
)

// notice is one system notice: a stable key (the ledger dedupes on it), what to say, and where it
// belongs - a site (a probe's) or the whole install ("").
type notice struct {
	key, title, detail string
	// level is how bad it is: noticeError (a failure: an update, a backup, a channel, a probe gone
	// quiet), noticeWarning (heading for one: a certificate ending, no backup lately) or "" for
	// news. The channels tell [ERROR] and [WARNING] in red and amber, the rest as [INFO].
	level            string
	host, site, view string // host label, site group, and the Argus view to link to
	minAge           time.Duration
	// cleared is the all-clear's title, told when this condition ends after being told ("" = none).
	cleared string
	// skip leaves a destination out (a failing channel isn't told about itself; a personal channel's
	// failure only goes to its owner).
	skip func(notifyDest) bool
	// pool groups an event with its siblings (one fleet update: "probe|7.0.31-r32"); member is its
	// line in the pooled message ("site1 (was 7.0.31-r31)"). Empty = told on its own.
	pool, member string
	// silent: a condition that holds but isn't told (a field kit away since long before Argus looked);
	// one told already still gets its all-clear.
	silent bool
}

const (
	noticeError   = "error"
	noticeWarning = "warning"
)

// noticePool is the "updated to" events held back to be told together, persisted across restarts.
type noticePool struct {
	Groups []noticePoolGroup `json:"groups"`
}

type noticePoolGroup struct {
	Key     string   `json:"key"`   // "probe|7.0.31-r32" or "updater|v0.2.16"
	First   int64    `json:"first"` // unix seconds the first member arrived
	Members []string `json:"members"`
}

// poolNotices adds this tick's pooled events to the pool and returns the pool and the notices of
// the groups whose hold is over: one message per group, or the single event's own words when the
// fleet update turned out to be one probe.
func poolNotices(pool noticePool, events []notice, now time.Time) (noticePool, []notice) {
	for _, n := range events {
		idx := -1
		for i, g := range pool.Groups {
			if g.Key == n.pool {
				idx = i
				break
			}
		}
		if idx < 0 {
			pool.Groups = append(pool.Groups, noticePoolGroup{Key: n.pool, First: now.Unix()})
			idx = len(pool.Groups) - 1
		}
		pool.Groups[idx].Members = append(pool.Groups[idx].Members, n.member)
	}
	var out []notice
	kept := pool.Groups[:0]
	for _, g := range pool.Groups {
		if now.Sub(time.Unix(g.First, 0)) < noticePoolHold {
			kept = append(kept, g)
			continue
		}
		what, version, _ := strings.Cut(g.Key, "|")
		n := notice{key: what + "-updated-pool:" + version + ":" + itoa64(g.First), view: "updates"}
		if len(g.Members) == 1 {
			site, prev, _ := strings.Cut(g.Members[0], " (was ")
			subject := "Probe " + site
			if what == "updater" {
				subject = "The updater of probe " + site
			}
			n.title, n.detail, n.site = subject+" updated to "+version, "It was on "+strings.TrimSuffix(prev, ")")+".", site
			n.host = "Probe " + site
		} else {
			if what == "updater" {
				n.title = "The updaters of " + plural(len(g.Members), "probe", "probes") + " updated to " + version
			} else {
				n.title = plural(len(g.Members), "probe", "probes") + " updated to " + version
			}
			n.detail = strings.Join(g.Members, ", ") + "."
		}
		out = append(out, n)
	}
	pool.Groups = kept
	return pool, out
}

// loadNoticePool and saveNoticePool keep the pool in app_meta, so a core restart in the middle of a
// fleet update loses nothing.
func (s *Server) loadNoticePool(ctx context.Context) noticePool {
	var pool noticePool
	if raw, ok, _ := s.st.MetaGet(ctx, noticePoolKey); ok && raw != "" {
		_ = json.Unmarshal([]byte(raw), &pool)
	}
	return pool
}

func (s *Server) saveNoticePool(ctx context.Context, pool noticePool) {
	if len(pool.Groups) == 0 {
		_ = s.st.MetaDelete(ctx, noticePoolKey)
		return
	}
	b, _ := json.Marshal(pool)
	_ = s.st.MetaSet(ctx, noticePoolKey, string(b))
}

// startNotices runs the system-notice loop in the background.
func (s *Server) startNotices(ctx context.Context) {
	go func() {
		first := time.NewTimer(90 * time.Second) // let the release/probe caches load first
		defer first.Stop()
		t := time.NewTicker(noticeInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-first.C:
			case <-t.C:
			}
			c, cancel := context.WithTimeout(ctx, 45*time.Second)
			s.noticeTick(c)
			cancel()
		}
	}()
}

func (s *Server) noticeTick(ctx context.Context) {
	setClockZone(s.coreClockTZ()) // for the notifier's field kits (kitquiet.go)
	if testrestore.Active() {
		return // a test restore sends no system notices either
	}
	channels, _ := s.st.EnabledNotifyChannels(ctx)
	userChannels, _ := s.st.EnabledUserNotifyChannels(ctx)
	var dests []notifyDest
	for _, d := range notifyDests(s.st, channels, userChannels, loadUserDirectory(ctx, s.st, time.Now(), s.mgr.Location()), s.logger) {
		if d.notices {
			dests = append(dests, d)
		}
	}

	var conds []notice
	conds = append(conds, s.releaseNotices()...)
	conds = append(conds, s.coreOSNotices()...)
	probeConds, probeEvents := s.probeNotices(ctx)
	conds = append(conds, probeConds...)
	conds = append(conds, channelFailingNotices(channels, userChannels)...)
	conds = append(conds, s.backupNotices(ctx)...)
	caConds, caEvents := s.caNotices(ctx, time.Now())
	conds = append(conds, caConds...)

	// Conditions: track since when each holds; tell the ones old enough; forget the ones that ended.
	keys := make([]string, 0, len(conds))
	for _, n := range conds {
		keys = append(keys, n.key)
	}
	since, err := s.st.SyncNoticeConditions(ctx, keys)
	if err == nil {
		now := time.Now()
		for _, n := range conds {
			if !n.silent && now.Sub(time.Unix(since[n.key], 0)) >= n.minAge {
				s.tellOnce(ctx, n, store.NoticeFact, dests, since[n.key])
			}
		}
		if sent, err := s.st.SentFacts(ctx); err == nil {
			for _, f := range sent {
				if _, holds := since[f.Key]; holds {
					continue
				}
				if f.Cleared != "" {
					s.tellCleared(ctx, f, now, dests)
				}
				_ = s.st.ReleaseNotice(ctx, f.Key)
			}
		}
	}

	// Events. The "updated to" ones of a fleet update wait in the pool and go out together.
	events := append(probeEvents, s.coreUpdateNotices()...)
	events = append(events, caEvents...)
	events = append(events, s.scanNotices(ctx)...)
	events = append(events, s.kitGone.take()...)
	var pooled []notice
	for _, n := range events {
		if n.pool != "" {
			pooled = append(pooled, n)
			continue
		}
		s.tellOnce(ctx, n, store.NoticeEvent, dests, 0)
	}
	pool := s.loadNoticePool(ctx)
	if len(pooled) > 0 || len(pool.Groups) > 0 {
		pool, due := poolNotices(pool, pooled, time.Now())
		s.saveNoticePool(ctx, pool)
		for _, n := range due {
			s.tellOnce(ctx, n, store.NoticeEvent, dests, 0)
		}
	}
	_ = s.st.PruneNoticeEvents(ctx)
}

// tellOnce sends a notice to the destinations it belongs to, unless it was told already. With no
// destination at all it isn't claimed, so it still goes out once someone turns notices on. A fact
// is claimed with what its all-clear needs (since when it held, the words, where it belonged).
func (s *Server) tellOnce(ctx context.Context, n notice, kind string, dests []notifyDest, since int64) {
	to := noticeTargets(n, dests)
	if len(to) == 0 {
		return
	}
	row := store.SentNotice{Key: n.key, Kind: kind}
	if kind == store.NoticeFact {
		row.Since, row.Cleared, row.Host, row.Site, row.View = since, n.cleared, n.host, n.site, n.view
	}
	if fresh, err := s.st.ClaimNotice(ctx, row); err != nil || !fresh {
		return
	}
	ev := notify.Event{
		Kind: "info", State: noticeState(n.level), Name: n.title, Detail: n.detail, Host: n.host, Site: n.site,
		When: time.Now().In(s.mgr.Location()), OpenURL: viewLink(s.mgr.PublicURL(), n.view),
	}
	s.logger.Info("notices: sending", "key", n.key, "channels", len(to))
	for _, d := range to {
		d.send(ctx, ev)
	}
}

// noticeState is the event state a notice's level is told with ("ok" for news).
func noticeState(level string) string {
	if level == "" {
		return "ok"
	}
	return level
}

// tellCleared sends a told condition's all-clear once it has ended: the same [INFO] shape, to the
// destinations the condition went to, saying how long it held. A failing channel's all-clear goes to
// that channel too (it delivers again). The ledger row is released by the caller.
func (s *Server) tellCleared(ctx context.Context, f store.SentNotice, now time.Time, dests []notifyDest) {
	to := noticeTargets(notice{key: f.Key, title: f.Cleared, host: f.Host, site: f.Site, view: f.View}, dests)
	if len(to) == 0 {
		return
	}
	ev := clearedEvent(f, now.In(s.mgr.Location()), s.mgr.PublicURL())
	s.logger.Info("notices: sending all-clear", "key", f.Key, "channels", len(to))
	for _, d := range to {
		d.send(ctx, ev)
	}
}

// clearedEvent words a condition's all-clear: its title, and since when and for how long it held.
func clearedEvent(f store.SentNotice, now time.Time, publicURL string) notify.Event {
	detail := "Cleared."
	if f.Since > 0 {
		started := time.Unix(f.Since, 0).In(now.Location())
		detail = "It held since " + started.Format("Jan 2, 15:04") + ", for " + notify.FormatDuration(now.Unix()-f.Since) + "."
	}
	return notify.Event{
		Kind: "info", State: "ok", Name: f.Cleared, Detail: detail, Host: f.Host, Site: f.Site,
		When: now, SinceSecs: max(0, now.Unix()-f.Since), OpenURL: viewLink(publicURL, f.View),
	}
}

// noticeTargets picks the notice-enabled destinations a notice belongs to: all of them for news about
// the whole install, those serving the site for a probe's, minus any the notice leaves out.
func noticeTargets(n notice, dests []notifyDest) []notifyDest {
	var to []notifyDest
	for _, d := range dests {
		if !d.notices || (n.skip != nil && n.skip(d)) {
			continue
		}
		if n.site == "" && d.scoped {
			continue // news about the whole install is not for a user limited to some sites
		}
		if n.site == "" || channelMatches(d.sites, 0, []string{n.site}, 0) {
			to = append(to, d)
		}
	}
	return to
}

// plural renders "1 device" / "3 devices".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// viewLink deep-links to an Argus view ("" without a public URL).
func viewLink(publicURL, view string) string {
	if publicURL == "" || view == "" {
		return ""
	}
	return strings.TrimRight(publicURL, "/") + "/?view=" + view
}

// releaseNotices: a newer Argus release than the one running.
func (s *Server) releaseNotices() []notice {
	latest := s.appLatest.get()
	if _, avail := appUpdateStatus(buildinfo.Version, latest); !avail || latest == "" {
		return nil
	}
	detail := "This instance runs " + buildinfo.Version + "."
	if s.cfg.SelfUpdateEnabled() {
		detail += "\nUpdate it on the Updates page."
	}
	return []notice{{key: "argus-release:" + latest, title: "Argus " + latest + " is available", detail: detail, view: "updates"}}
}

// coreUpdateNotices: the outcome of a core self-update (the sidecar reports it in the update dir;
// a failure has already been rolled back).
func (s *Server) coreUpdateNotices() []notice {
	st, err := s.currentUpdateState()
	if err != nil || (st.State != "success" && st.State != "failed") {
		return nil
	}
	id := st.Target + "|" + st.FinishedAt
	if st.State == "success" {
		return []notice{{key: "core-update:" + id, title: "Argus updated to " + st.Target, detail: "The update from " + st.From + " finished and Argus restarted on the new version.", view: "updates"}}
	}
	detail := "Argus is still on " + st.From + "."
	if st.Message != "" {
		detail = st.Message + "\n" + detail
	}
	return []notice{{level: noticeError, key: "core-update:" + id, title: "Argus update to " + st.Target + " failed", detail: detail, view: "updates"}}
}

// coreOSNotices: the core VM's pending security updates, a reboot it needs, and a Zabbix server minor
// update. Security updates apply by themselves, so only ones still pending after two days are news.
func (s *Server) coreOSNotices() []notice {
	v := s.coreOSStatus()
	if !v.Available {
		return nil
	}
	var out []notice
	if v.SecUpdates > 0 {
		out = append(out, notice{key: "core-os-updates", title: "Security updates pending on the core VM",
			detail: plural(v.SecUpdates, "security update has", "security updates have") + " been waiting for over two days; automatic patching may be stuck.",
			view:   "updates", minAge: 48 * time.Hour, cleared: "Security updates applied on the core VM"})
	}
	if v.RebootRequired {
		out = append(out, notice{key: "core-reboot", title: "The core VM needs a reboot",
			detail: "Updates installed on the core VM need a restart to take effect. It reboots in its reboot window, or restart it yourself.",
			view:   "updates", minAge: 24 * time.Hour, cleared: "The core VM rebooted"})
	}
	if v.ZbxCandidate != "" && v.ZbxServer != "" && v.ZbxCandidate != v.ZbxServer {
		out = append(out, notice{key: "core-zabbix:" + v.ZbxCandidate, title: "Zabbix " + v.ZbxCandidate + " is available for the core",
			detail: "The core runs Zabbix server " + v.ZbxServer + ". It updates in its Zabbix update window, set on the Updates page.",
			view:   "updates", minAge: 24 * time.Hour})
	}
	return out
}

// probeNotices: per probe, a probe or updater behind the newest release (for six hours: the fleet
// normally updates itself sooner), pending OS updates or a reboot on a probe VM, a minute report that
// stopped reaching Argus (probereport.go), and the outcome of self-updates - a new version reported
// (success) or a handed-out update not running in time (failed).
func (s *Server) probeNotices(ctx context.Context) (conds, events []notice) {
	agents, err := s.st.ProbeAgents(ctx)
	if err != nil {
		return nil, nil
	}
	target, err := s.st.ProbeTargetVersion(ctx)
	if err != nil {
		target = "latest"
	}
	latest, updLatest := s.probeLatest.get(), s.updaterLatest.get()
	for name, ag := range agents {
		site := probeSite(name)
		host := "Probe " + site
		if ag.Version != "" && updateStatus(ag.Version, target, latest) == "outdated" {
			conds = append(conds, notice{key: "probe-behind:" + name + ":" + latest, title: "Probe " + site + " is behind",
				detail: "It runs " + ag.Version + "; " + latest + " is available.", host: host, site: site, view: "updates", minAge: 6 * time.Hour})
		}
		if ag.SelfUpdate && ag.UpdaterVersion != "" && updaterStatus(ag.UpdaterVersion, updLatest) == "outdated" {
			conds = append(conds, notice{key: "updater-behind:" + name + ":" + updLatest, title: "The updater of probe " + site + " is behind",
				detail: "It runs " + ag.UpdaterVersion + "; " + updLatest + " is available.", host: host, site: site, view: "updates", minAge: 6 * time.Hour})
		}
		if ag.OSReportedAt > 0 && ag.SecUpdates > 0 {
			conds = append(conds, notice{key: "probe-os-updates:" + name, title: "Security updates pending on probe " + site,
				detail: plural(ag.SecUpdates, "security update has", "security updates have") + " been waiting for over two days; automatic patching may be stuck.",
				host:   host, site: site, view: "updates", minAge: 48 * time.Hour, cleared: "Security updates applied on probe " + site})
		}
		if ag.OSReportedAt > 0 && ag.RebootRequired {
			conds = append(conds, notice{key: "probe-reboot:" + name, title: "Probe " + site + " needs a reboot",
				detail: "Updates installed on the probe VM need a restart to take effect.", host: host, site: site, view: "updates", minAge: 24 * time.Hour,
				cleared: "Probe " + site + " rebooted"})
		}
		// Argus changed the probe's process counts: told once per decision, while it is recent. A
		// decision that put a kind back after a raise that didn't help says so in its title.
		if pc := ag.Procs; pc.Note != "" && pc.DecidedAt > 0 && time.Since(time.Unix(pc.DecidedAt, 0)) < procSettle {
			title := "Probe " + site + ": process counts adjusted"
			for _, h := range pc.Held {
				if h.At == pc.DecidedAt {
					title = "Probe " + site + ": a process raise didn't help"
				}
			}
			how := ""
			if pc.Pending() {
				how = " They apply at the probe's next start."
				if s.mgr.ProbeAutoscale() == settings.AutoscaleRestart && pc.Restarts {
					how = " Its updater restarts it to apply them (a few seconds; collected data is kept)."
				}
			}
			events = append(events, notice{key: "probe-procs:" + name + ":" + itoa64(pc.DecidedAt), title: title,
				detail: pc.Note + "." + how, host: host, site: site, view: "probes"})
		}
		// Short on CPU, or a raise that didn't help: told once while it lasts.
		if ag.Procs.CPU.Starved || len(ag.Procs.Held) > 0 {
			if s.mgr.ProbeAutoscale() != settings.AutoscaleOff {
				title, detail := probeCPUNotice(site, ag)
				conds = append(conds, notice{level: noticeWarning, key: "probe-cpu:" + name, title: title, detail: detail, host: host, site: site, view: "probes",
					cleared: "Probe " + site + " is no longer short on CPU"})
			}
		}
		events = append(events, s.selfUpdateEvents(ctx, name, "probe", ag.Version, noticeProbeVerPrefix, noticeProbePending, host, site)...)
		if ag.UpdaterVersion != "" {
			events = append(events, s.selfUpdateEvents(ctx, name, "updater", ag.UpdaterVersion, noticeUpdVerPrefix, noticeUpdPending, host, site)...)
		}
	}
	conds = append(conds, s.probeReportNotices(ctx, agents)...)
	conds = append(conds, s.kitQuietNotices(ctx, agents, windowClock(s.mgr), time.Now().Unix())...)
	return conds, events
}

// selfUpdateEvents turns a probe's (or its updater's) version history into events: a changed version
// is an update that went through; an update Argus handed out that isn't running after the grace time
// failed (the updater rolled it back), and at once when its sidecar says it didn't take and why.
func (s *Server) selfUpdateEvents(ctx context.Context, proxy, what, version, verPrefix, pendPrefix, host, site string) []notice {
	_, failPrefix, whyPrefix := updateResultKeys(what)
	var out []notice
	subject := "Probe " + site
	if what == "updater" {
		subject = "The updater of probe " + site
	}
	changed := false
	if version != "" {
		prev, seen, _ := s.st.MetaGet(ctx, verPrefix+proxy)
		if seen && prev != "" && prev != version {
			changed = true
			out = append(out, notice{key: what + "-updated:" + proxy + ":" + version, title: subject + " updated to " + version,
				detail: "It was on " + prev + ".", host: host, site: site, view: "updates",
				pool: what + "|" + version, member: site + " (was " + prev + ")"})
			_ = s.st.MetaDelete(ctx, failPrefix+proxy) // an earlier update that didn't take is moot now
			_ = s.st.MetaDelete(ctx, whyPrefix+proxy)
		}
		if !seen || prev != version {
			_ = s.st.MetaSet(ctx, verPrefix+proxy, version)
		}
	}
	// The sidecar said an update didn't take: failed now, for its reason, hand-out or fleet target.
	if n, ok := s.reportedUpdateFailure(ctx, proxy, what, subject, version, pendPrefix, host, site); ok {
		out = append(out, n)
	}
	if pend, ok, _ := s.st.MetaGet(ctx, pendPrefix+proxy); ok {
		tag, at, _ := strings.Cut(pend, "|")
		// A hand-out is done when the probe reports the tag's version. A rolling tag (latest,
		// testing) has no version of its own: it's done when the version changed since the hand-out
		// (the "updated to" notice above), or when the probe already runs the newest published
		// version (an Update on a current probe re-pulls the same image).
		newest := s.probeLatest.get()
		if what == "updater" {
			newest = s.updaterLatest.get()
		}
		switch {
		case versionMatchesTag(version, tag), changed, rollingTag(tag) && versionMatchesTag(version, newest):
			_ = s.st.MetaDelete(ctx, pendPrefix+proxy)
		case time.Since(time.Unix(atoi64(at), 0)) > selfUpdateGrace:
			out = append(out, notice{level: noticeError, key: what + "-update-failed:" + proxy + ":" + tag + ":" + at, title: subject + " failed to update to " + tag,
				detail: "It's still on " + version + " " + fmt.Sprint(int(selfUpdateGrace.Minutes())) + " minutes after the update was handed out; the updater rolls back a version that doesn't start healthy.",
				host:   host, site: site, view: "updates"})
			_ = s.st.MetaDelete(ctx, pendPrefix+proxy)
			_ = s.st.MetaSet(ctx, failPrefix+proxy, tag+"|"+itoa64(time.Now().Unix()))
			_ = s.st.MetaDelete(ctx, whyPrefix+proxy) // no word from the sidecar: an older reason isn't this one's
		}
	}
	return out
}

// versionMatchesTag reports whether a reported version is the handed-out tag ("7.0.31-r3" vs a tag
// "7.0.31-r3" or "v0.2.5" vs "0.2.5"). A rolling tag never matches: it names no version.
func versionMatchesTag(version, tag string) bool {
	v, t := strings.TrimPrefix(version, "v"), strings.TrimPrefix(tag, "v")
	return v != "" && t != "" && !rollingTag(t) && (v == t || strings.HasPrefix(v, t+"+"))
}

// rollingTag says whether an image tag moves with releases rather than naming one.
func rollingTag(tag string) bool { return tag == "latest" || tag == "testing" }

// scanNotices: discovery jobs that finished since the last look. The first run only sets the mark.
func (s *Server) scanNotices(ctx context.Context) []notice {
	jobs, err := s.st.ListDiscoveryJobs(ctx, 50)
	if err != nil {
		return nil
	}
	markRaw, seen, _ := s.st.MetaGet(ctx, noticeWatermarkScans)
	mark := atoi64(markRaw)
	newest := mark
	var finished []store.DiscoveryJob
	for _, j := range jobs {
		if j.Kind == "cert" {
			continue // a certificate check, not a discovery
		}
		if (j.State == "done" || j.State == "failed") && j.CompletedAt > mark {
			finished = append(finished, j)
		}
	}
	jobs = finished
	s.adjustNewCounts(ctx, jobs) // devices already monitored aren't new, as on the Discovery page
	var out []notice
	for _, j := range jobs {
		if (j.State != "done" && j.State != "failed") || j.CompletedAt <= mark {
			continue
		}
		if j.CompletedAt > newest {
			newest = j.CompletedAt
		}
		if !seen {
			continue
		}
		site := probeSite(j.ProxyName)
		what, target := "Discovery scan", j.CIDR
		if j.Kind == "unifi" {
			what, target = "UniFi sweep", j.ControllerName
		}
		n := notice{key: fmt.Sprintf("scan-done:%d", j.ID), site: site, view: "discovery"}
		if j.State == "failed" {
			n.title = what + " failed"
			n.detail = strings.TrimSpace(target + " on probe " + site + ": " + j.Error)
		} else {
			n.title = what + " finished"
			n.detail = fmt.Sprintf("%s on probe %s: %s found, %d new.", target, site, plural(j.Found, "device", "devices"), j.NewCount)
			if j.NewCount > 0 {
				n.detail += " Review them in Discovery."
			}
		}
		out = append(out, n)
	}
	if newest > mark || !seen {
		if newest == 0 {
			newest = time.Now().Unix()
		}
		_ = s.st.MetaSet(ctx, noticeWatermarkScans, itoa64(newest))
	}
	return out
}

// channelFailingNotices: a channel whose deliveries have kept failing for half an hour (its last
// attempt failed, and nothing has gone through since). A shared channel is reported on the other
// channels; a personal one only on its owner's other personal channels.
func channelFailingNotices(channels []store.NotifyChannel, userChannels []store.UserNotifyChannel) []notice {
	var out []notice
	for _, c := range channels {
		if c.LastErrorAt == 0 || c.LastErrorAt <= c.LastSentAt {
			continue
		}
		key := store.DeliveryKey(store.DeliveryGlobal, c.ID)
		out = append(out, notice{level: noticeError, key: "channel-failing:" + key, title: "Notification channel failing: " + c.Name,
			detail: "Its deliveries keep failing: " + c.LastError, view: "notifications", minAge: 30 * time.Minute,
			skip: func(d notifyDest) bool { return d.key == key }, cleared: "Notification channel delivering again: " + c.Name})
	}
	for _, c := range userChannels {
		if c.LastErrorAt == 0 || c.LastErrorAt <= c.LastSentAt {
			continue
		}
		key, owner := store.DeliveryKey(store.DeliveryUser, c.ID), c.UserID
		label := map[string]string{"telegram": "Telegram", "discord": "Discord"}[c.Type]
		if label == "" {
			label = c.Type
		}
		out = append(out, notice{level: noticeError, key: "channel-failing:" + key, title: "Your " + label + " channel is failing",
			detail: "Its deliveries keep failing: " + c.LastError, view: "account", minAge: 30 * time.Minute,
			skip: func(d notifyDest) bool { return d.key == key || d.kind != store.DeliveryUser || d.userID != owner }})
	}
	return out
}
