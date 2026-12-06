// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 g-guglielmi

package server

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"argus/internal/notify"
	"argus/internal/settings"
	"argus/internal/store"
	"argus/internal/testrestore"
	"argus/internal/zabbix"
)

const (
	// minHoldGraceSecs is the least a held alert waits after its master recovers (the alert delay if
	// longer): enough for a reconnecting probe's buffered data to close its "no data" problems.
	minHoldGraceSecs   = 90
	notifyPollInterval = 30 * time.Second
	notifyBaselineKey  = "notifier_baseline"
	// lateSlackSecs is how long before Argus's previous read of the problem list a problem must have
	// begun, without being in it, to count as heard of late: Zabbix only just got its readings, from a
	// probe (or an agent) sending what it stored while it couldn't reach the core. Zabbix dates such a
	// problem by its readings, so the backlog opens problems that the next live check closes again.
	lateSlackSecs = 120
	// notifyLastReadKey is when the alert loop last read the problem list (unix s), kept across restarts:
	// a problem that began while Argus was down isn't late, Argus just wasn't looking.
	notifyLastReadKey = "notifier_last_read"
	// Set once the alerts already firing when per-channel delivery tracking arrived were credited to the
	// channels that got them under the old "every matching channel" routing, so they still resolve there.
	notifyDeliveriesKey = "notifier_deliveries_backfilled"
	// Set once the Argus-raised problems present when they were introduced were baselined.
	notifySynthBaselineKey = "notifier_synth_baseline"
)

// StartNotifier runs the alerting loop: it polls Zabbix problems, applies the same
// suppression rules as the Overview (hidden / paused / acknowledged stay quiet), debounces
// flapping, and dispatches problem/recovery notifications to the configured channels.
func StartNotifier(ctx context.Context, st *store.Store, zbx *zabbix.Client, logger *slog.Logger, mgr *settings.Manager, secret string) {
	ticker := time.NewTicker(notifyPollInterval)
	defer ticker.Stop()
	// Run one tick shortly after start (seeds the baseline), then on the interval.
	first := time.NewTimer(5 * time.Second)
	defer first.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
			notifyTick(ctx, st, zbx, logger, mgr, secret)
		case <-ticker.C:
			notifyTick(ctx, st, zbx, logger, mgr, secret)
		}
	}
}

// notifyDest is one alert destination - a global channel or a personal one - with its routing
// (sites + severity floor), its escalation ("notify after") and reminder ("remind every") timing, and
// a send that records the outcome on the channel's delivery-health line.
type notifyDest struct {
	key     string // store.DeliveryKey
	kind    string // store.DeliveryGlobal | store.DeliveryUser
	id      int64
	sites   []string
	minSev  int
	delay   int64    // seconds
	repeat  int64    // seconds to the first reminder, doubling after (reminderGap); 0 = no reminders
	remSev  int      // reminders only at or above this severity
	tags    []string // only hosts with one of these tags; empty = every host
	alerts  bool     // carries problem alerts (a channel can carry only system notices)
	notices bool     // carries Argus's system notices
	userID  int64    // a personal channel's owner (0 for a shared channel)
	call    bool     // "Who to call": its alerts carry the site's internet line and contact (siteinfo.go)
	runbook bool     // "Runbook notes": its alerts carry the sensor's runbook (runbooks.go)
	scoped  bool     // a personal channel of a user limited to some sites (scope.go)
	// quietFloor > 0 while its owner's quiet hours are on: only problems at or above it are sent now;
	// a quieter one waits (and goes out once the quiet hours end, if still open).
	quietFloor int
	created    int64  // unix s
	label      string // how the incident timeline names it: "IT team (Telegram)"
	send       func(ctx context.Context, ev notify.Event) error
}

// hostRoute is what decides which channels hear of a host's problem: its groups (sites) and its tags.
type hostRoute struct {
	groups []string
	tags   []string
}

func (d notifyDest) serves(h hostRoute, sev int) bool {
	return d.alerts && channelMatches(d.sites, d.minSev, h.groups, sev) && tagsMatch(d.tags, h.tags)
}

// tagsMatch reports whether a channel limited to some tags serves a host with these (no limit = yes).
func tagsMatch(want, have []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		for _, h := range have {
			if w == h {
				return true
			}
		}
	}
	return false
}

// effectiveTagNames is every host's tags for routing: its own and its probe's.
func effectiveTagNames(ctx context.Context, st *store.Store, hosts []zabbix.Host) map[string][]string {
	own, _ := st.HostTags(ctx)
	probe, _ := st.ProbeTags(ctx)
	out := map[string][]string{}
	if len(own) == 0 && len(probe) == 0 {
		return out
	}
	for _, h := range hosts {
		proxy := h.ProxyID
		if proxy == "" {
			proxy = "0"
		}
		ts := append(append([]string{}, own[h.HostID]...), probe[proxy]...)
		if len(ts) > 0 {
			out[h.HostID] = ts
		}
	}
	return out
}

// quietFor reports whether the destination's owner is in quiet hours that hold this severity.
func (d notifyDest) quietFor(sev int) bool { return d.quietFloor > 0 && sev < d.quietFloor }

// noSite is a site no host group can be in: a personal channel whose sites don't meet its owner's
// serves it alone, so it serves nothing (an empty list would mean every site).
const noSite = "\x00"

// userRecipient is an active user an email channel set to "registered users" delivers to, with the
// sites they may see.
type userRecipient struct {
	email string
	scope siteScope
}

// reaches reports whether an alert or notice may go to this user: an alert on a host in their sites,
// a notice about one of their sites (a probe's), and a notice about the whole install only when they
// see every site.
func (u userRecipient) reaches(ev notify.Event) bool {
	if u.scope.all {
		return true
	}
	if len(ev.Groups) > 0 {
		return u.scope.sees(ev.Groups)
	}
	return ev.Site != "" && u.scope.coversGroup(ev.Site)
}

// userDirectory is who the notifier can reach and what each user may see (per-site visibility), and
// whose quiet hours are on.
type userDirectory struct {
	recipients []userRecipient     // active users, for the email-to-users channels
	scopes     map[int64]siteScope // every user's sites, for their personal channels
	quiet      map[int64]int       // users in their quiet hours now -> the lowest severity still sent
	names      map[int64]string    // every user's name, for the timeline's personal channels
}

// inQuietHours reports whether minute-of-day m falls in [start, end), which may wrap past midnight.
func inQuietHours(start, end, m int) bool {
	if start < 0 || end < 0 || start == end {
		return false
	}
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end
}

// loadUserDirectory reads the users once per tick. A user it can't find sees nothing, so a personal
// channel never outlives its owner's limits.
func loadUserDirectory(ctx context.Context, st *store.Store, now time.Time, loc *time.Location) userDirectory {
	dir := userDirectory{scopes: map[int64]siteScope{}, quiet: map[int64]int{}, names: map[int64]string{}}
	users, err := st.ListUsers(ctx)
	if err != nil {
		return dir
	}
	lt := now.In(loc)
	minute := lt.Hour()*60 + lt.Minute()
	for i := range users {
		u := &users[i]
		sc := scopeOf(u)
		dir.scopes[u.ID] = sc
		dir.names[u.ID] = userLabel(u)
		if inQuietHours(u.QuietStart, u.QuietEnd, minute) {
			floor := u.QuietFloor
			if floor < 2 || floor > 5 {
				floor = 4
			}
			dir.quiet[u.ID] = floor
		}
		if !u.Disabled {
			dir.recipients = append(dir.recipients, userRecipient{email: u.Email, scope: sc})
		}
	}
	return dir
}

// notifyDests turns the enabled global and personal channels into one destination list. A personal
// channel serves only its owner's sites, whatever sites it was set to.
func notifyDests(st *store.Store, channels []store.NotifyChannel, userChannels []store.UserNotifyChannel, dir userDirectory, logger *slog.Logger) []notifyDest {
	out := make([]notifyDest, 0, len(channels)+len(userChannels))
	for _, c := range channels {
		c := c
		out = append(out, notifyDest{
			key: store.DeliveryKey(store.DeliveryGlobal, c.ID), kind: store.DeliveryGlobal, id: c.ID,
			sites: c.Sites, tags: c.Tags, minSev: c.MinSeverity, delay: int64(c.DelayMin) * 60, repeat: int64(c.RepeatMin) * 60,
			remSev: c.RepeatSev, alerts: c.Alerts, notices: c.Notices, call: c.WhoToCall, runbook: c.Runbooks, created: c.CreatedAt.Unix(),
			label: c.Name + " (" + channelTypeName(c.Type) + ")",
			send: paced(store.DeliveryKey(store.DeliveryGlobal, c.ID), c.Type, func(ctx context.Context, ev notify.Event) error {
				return sendGlobal(ctx, st, c, dir.recipients, ev, logger)
			}),
		})
	}
	for _, c := range userChannels {
		c := c
		sc := dir.scopes[c.UserID]
		sites := sc.narrow(c.Sites)
		if !sc.all && len(sites) == 0 {
			sites = []string{noSite}
		}
		out = append(out, notifyDest{
			key: store.DeliveryKey(store.DeliveryUser, c.ID), kind: store.DeliveryUser, id: c.ID,
			sites: sites, tags: c.Tags, minSev: c.MinSeverity, delay: int64(c.DelayMin) * 60, repeat: int64(c.RepeatMin) * 60,
			remSev: c.RepeatSev, alerts: c.Alerts, notices: c.Notices, call: c.WhoToCall, runbook: c.Runbooks, userID: c.UserID, scoped: !sc.all, quietFloor: dir.quiet[c.UserID], created: c.CreatedAt.Unix(),
			label: dir.names[c.UserID] + "'s " + channelTypeName(c.Type),
			send:  paced(store.DeliveryKey(store.DeliveryUser, c.ID), c.Type, func(ctx context.Context, ev notify.Event) error { return sendPersonal(ctx, st, c, ev, logger) }),
		})
	}
	return out
}

// The chat services take a burst badly: Telegram allows about a message a second to a chat and 20 a
// minute to a group, a Discord webhook 30 a minute, Slack and Teams about one a second, and answer
// the rest with HTTP 429 and a wait. One incident on many sensors used to lose part of itself to
// that (a controller update: 55 alerts in a minute, Telegram refused the last 20). So the sends to
// one destination are spaced by sendGap for its service, and when the service asks for a pause
// anyway, that send waits it out (up to rateLimitWait) and goes again, and the destination's next
// sends wait too. Email has no such limit. Pacing stretches a tick, never a send: the alert goes out
// a little later, not never.
const rateLimitWait = 90 * time.Second

var pacing struct {
	mu   sync.Mutex
	next map[string]time.Time // destination key -> not before
}

// sendGap is the least time between two sends to one destination of a service.
func sendGap(typ string) time.Duration {
	switch typ {
	case "telegram":
		return 3 * time.Second
	case "discord":
		return 2 * time.Second
	case "slack", "teams", "ntfy", "gotify", "pushover", "webhook":
		return time.Second
	}
	return 0
}

// paced wraps a destination's send with the pacing above.
func paced(key, typ string, send func(context.Context, notify.Event) error) func(context.Context, notify.Event) error {
	gap := sendGap(typ)
	if gap == 0 {
		return send
	}
	return func(ctx context.Context, ev notify.Event) error {
		if err := pacingWait(ctx, key); err != nil {
			return err
		}
		err := send(ctx, ev)
		if rl, ok := notify.AsRateLimited(err); ok {
			wait := rl.After
			if wait <= 0 {
				wait = gap * 5
			}
			if wait > rateLimitWait {
				pacingNext(key, time.Now().Add(wait))
				return err // too long to hold a tick for: the next tick's sends to it wait it out
			}
			pacingNext(key, time.Now().Add(wait))
			if err := pacingWait(ctx, key); err != nil {
				return err
			}
			err = send(ctx, ev)
		}
		pacingNext(key, time.Now().Add(gap))
		return err
	}
}

// pacingWait sleeps until the destination may be sent to again (or ctx ends).
func pacingWait(ctx context.Context, key string) error {
	pacing.mu.Lock()
	at := pacing.next[key]
	pacing.mu.Unlock()
	if d := time.Until(at); d > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
	return nil
}

// pacingNext notes when the destination may be sent to again (only ever later than it already was).
func pacingNext(key string, at time.Time) {
	pacing.mu.Lock()
	defer pacing.mu.Unlock()
	if pacing.next == nil {
		pacing.next = map[string]time.Time{}
	}
	if at.After(pacing.next[key]) {
		pacing.next[key] = at
	}
}

func notifyTick(ctx context.Context, st *store.Store, zbx *zabbix.Client, logger *slog.Logger, mgr *settings.Manager, secret string) {
	if !zbx.Authenticated() {
		return
	}
	// A test restore hears none of the real core's probes, so everything looks down to it: it alerts
	// nobody and queues nothing. Once the test ends, the next pass sends what is open then.
	if testrestore.Active() {
		return
	}
	// Read the live values each tick so a Settings change takes effect without a restart.
	publicURL := mgr.PublicURL()
	loc := mgr.Location()
	flapDelay := mgr.AlertDelay()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	problems, err := zbx.AllProblems(ctx)
	if err != nil {
		logger.Warn("notifier: fetch problems", "err", err)
		return
	}
	notifierRanAt.Store(time.Now().Unix()) // the heartbeat's "alert loop is running" (heartbeat.go)
	var lastRead int64
	if v, ok, _ := st.MetaGet(ctx, notifyLastReadKey); ok {
		lastRead = atoi64(v)
	}
	_ = st.MetaSet(ctx, notifyLastReadKey, strconv.FormatInt(time.Now().Unix(), 10))

	// One-time baseline: on the very first run, record everything currently active as
	// 'baseline' so a fresh install (or a Zabbix already full of problems) doesn't spam.
	if _, done, _ := st.MetaGet(ctx, notifyBaselineKey); !done {
		now := time.Now().Unix()
		for _, p := range problems {
			if atoi(p.Severity) < 2 {
				continue
			}
			_ = st.UpsertNotifyState(ctx, store.NotifyState{
				EventID: p.EventID, Name: p.Name, Severity: atoi(p.Severity),
				State: "baseline", FirstSeen: now,
			})
		}
		_ = st.MetaSet(ctx, notifyBaselineKey, "1")
		logger.Info("notifier: seeded baseline; alerting begins from now")
		return
	}

	// Suppression + attribution context, mirroring handleProblems.
	tids := make([]string, 0, len(problems))
	for _, p := range problems {
		tids = append(tids, p.ObjectID)
	}
	targets, terr := zbx.TriggerTargets(ctx, tids)
	// Argus-raised problems (a sensor that stopped collecting, an unreachable agent) join Zabbix's. The
	// first time this runs, the ones already present are baselined like a fresh install's problems.
	synth := syntheticProblems(ctx, st, zbx, true)
	rediscoverRenumbered(ctx, zbx, logger, synth.rediscover)
	recordArgusIncidents(ctx, st, synth) // the incident history keeps what Zabbix doesn't
	if _, done, _ := st.MetaGet(ctx, notifySynthBaselineKey); !done {
		// Every sensor already failing and every interface already down counts as known - including
		// those not yet old enough to be a problem.
		baseline := func(id, name string, sev int) {
			_ = st.UpsertNotifyState(ctx, store.NotifyState{EventID: id, Name: name, Severity: sev, State: "baseline", FirstSeen: time.Now().Unix()})
		}
		for _, p := range synth.problems {
			baseline(p.EventID, p.Name, atoi(p.Severity))
		}
		for id := range synth.silent {
			baseline(id, "not supported", atoi(synthSevUnsupported))
		}
		_ = st.MetaSet(ctx, notifySynthBaselineKey, "2")
	}
	problems, targets = synth.merge(problems, targets)
	// Sensors gone from the device: their problems can't clear (gone.go).
	lost := lostItemsOf(ctx, zbx, targets)
	gone := switchedOff(lost, time.Now())
	hiddenHosts, _ := st.ActiveSuppressionMap(ctx, "hide", "host")
	hiddenItems, _ := st.ActiveSuppressionMap(ctx, "hide", "item")
	acked, _ := st.ActiveSuppressionMap(ctx, "ack", "event")

	// Host -> group names, for per-site channel routing (and its name, for the hosts an alert holds).
	hostGroups := map[string][]string{}
	hostNames := map[string]string{}
	hosts, herr := zbx.Hosts(ctx)
	if herr == nil {
		for _, h := range hosts {
			hostNames[h.HostID] = h.Name
			names := make([]string, 0, len(h.Groups))
			for _, g := range h.Groups {
				names = append(names, g.Name)
			}
			hostGroups[h.HostID] = names
		}
	}

	// Host -> its tags (its own and its probe's), for channels limited to some tags.
	hostTags := map[string][]string{}
	if herr == nil {
		hostTags = effectiveTagNames(ctx, st, hosts)
	}
	// Site info, for the channels that say who to call (siteinfo.go).
	pruneIncidentLogDaily(ctx, st)
	sites, _ := st.SiteInfos(ctx)
	runbooks := loadRunbooks(ctx, st) // what to do, for the "Runbook notes" channels

	channels, _ := st.EnabledNotifyChannels(ctx)
	userChannels, _ := st.EnabledUserNotifyChannels(ctx)
	dests := notifyDests(st, channels, userChannels, loadUserDirectory(ctx, st, time.Now(), loc), logger)
	// Hosts in a maintenance window (maintenance.go): their problems wait, as a paused host's do.
	windows, _ := st.MaintenanceWindows(ctx)
	inMaint := maintenanceHits(windows, hostGroups, loc, time.Now())
	states, err := st.NotifyStates(ctx)
	if err != nil {
		logger.Warn("notifier: load states", "err", err)
		return
	}
	if _, done, _ := st.MetaGet(ctx, notifyDeliveriesKey); !done {
		backfillDeliveries(ctx, st, states, dests, hostGroups)
		_ = st.MetaSet(ctx, notifyDeliveriesKey, "1")
	}
	deliveries, err := st.NotifyDeliveries(ctx)
	if err != nil {
		logger.Warn("notifier: load deliveries", "err", err)
		return
	}
	activeIDs := make(map[string]zabbix.Problem, len(problems))
	for _, p := range problems {
		activeIDs[p.EventID] = p
	}
	// Sends that failed earlier go again first (what is still true), so a channel reads an incident
	// in order.
	pending, recapped := drainOutbox(ctx, st, dests, activeIDs, logger, time.Now())

	// Master sensors: a host's ping (or chosen sensor) and its site's probe hold its other alerts while down.
	settle := int64(mgr.Settle() / time.Second)
	noteMastersDown(masterDown(problems, targets), time.Now().Unix())
	masters := loadMasters(ctx, st, zbx, hosts, problems, targets, settle)
	kitHere := kitStates(ctx, st, zbx, masters, windowClock(mgr))
	grace := int64(flapDelay / time.Second)
	if grace < minHoldGraceSecs {
		grace = minHoldGraceSecs
	}
	lateWait := max(settle, grace) // how long a problem heard of late waits (below)

	// The notes on sensors in trouble go out with their alerts; once a sensor is OK they clear (below).
	notes, _ := st.LiveSensorNotes(ctx)

	// Incident starts handed over by alerts that closed on a severity change, keyed by host|item: the
	// problem that took over inherits them, so its "Recovered after" covers the whole incident.
	inherited := map[string]int64{}

	// --- recoveries: fired problems that are no longer active ---
	for eid, stt := range states {
		if _, stillActive := activeIDs[eid]; stillActive {
			continue
		}
		// Its host was deleted: Zabbix dropped the problem with it. Nothing came back, so no RESOLVED.
		if hostDeleted(stt.HostID) {
			if stt.State != "baseline" {
				closeDeletedAlert(ctx, st, eid)
			}
			_ = st.DeleteNotifyState(ctx, eid)
			continue
		}
		// Its sensor was removed from the host with its sensor set: nothing came back either.
		if itemRemoved(stt.ItemID) {
			if stt.State != "baseline" {
				closeRemovedAlert(ctx, st, eid)
			}
			_ = st.DeleteNotifyState(ctx, eid)
			continue
		}
		// A sensor that is still not supported but no longer counts as an outage (it never collected):
		// keep its baseline, and drop an alert already sent for it without a recovery notice.
		if synth.silent[eid] {
			if stt.State != "baseline" {
				_ = st.DeleteNotifyState(ctx, eid)
			}
			continue
		}
		// A warning that gives way to its sensor's error trigger (or the reverse) is a severity change,
		// not a recovery: the band triggers ("warn and below high" / "high") hand over on the same
		// sensor, so the old one closing would otherwise send a false RESOLVED mid-incident. RESOLVED
		// goes out only once the sensor has no open problem left. The channels the old alert reached
		// move over to the new one, so they all hear when the incident ends.
		if succ := sensorSuccessor(stt, problems, targets); stt.State == "firing" && succ != "" {
			logger.Info("notifier: severity change on the same sensor, no recovery sent", "event", eid, "host", stt.HostName, "name", stt.Name)
			k := stt.HostID + "|" + stt.ItemID
			if s := incidentStart(stt); inherited[k] == 0 || s < inherited[k] {
				inherited[k] = s
			}
			_ = st.MoveNotifyDeliveries(ctx, eid, succ)
			for key, d := range deliveries[eid] {
				if deliveries[succ] == nil {
					deliveries[succ] = map[string]store.NotifyDelivery{}
				}
				if _, has := deliveries[succ][key]; !has {
					d.EventID = succ
					deliveries[succ][key] = d
				}
			}
		} else if stt.State == "firing" && len(deliveries[eid]) > 0 {
			value, _ := reading(ctx, zbx, stt.ItemID, false, time.Now().In(loc))
			ev := notify.Event{
				Kind: "recovery", Severity: stt.Severity, State: "ok",
				Host: stt.HostName, Name: recoveryTitle(stt), Site: primarySite(hostGroups[stt.HostID]), Groups: hostGroups[stt.HostID], When: time.Now().In(loc),
				SinceSecs: time.Now().Unix() - incidentStart(stt), OpenURL: OpenLink(publicURL, stt.HostID, stt.ItemID),
				Value: value, ChartPNG: alertChart(ctx, zbx, stt.ItemID, "ok"),
			}
			ev.Note, ev.NoteBy = noteFor(notes, stt.ItemID, eid)
			ev.Behind = masters.behindFor(stt.HostID, []masterRef{{id: stt.ItemID}}, hostNames)
			ev.Vendor = vendorLine(vendors.wordForItem(stt.ItemID), loc)
			told, trying, dropped := 0, 0, 0
			for _, d := range dests {
				if _, got := deliveries[eid][d.key]; got && !d.quietFor(stt.Severity) {
					if k := pendingKey(eid, d.key); pending[k] || recapped[k] {
						// Its alert never got out: nothing to resolve there. The recap tells of it.
						if pending[k] {
							recapDropped(ctx, st, d, stt.HostName, stt.Name, time.Unix(incidentStart(stt), 0).In(loc), time.Now().In(loc))
							_ = st.DeleteOutboxPair(ctx, eid, d.key)
							delete(pending, k)
						}
						dropped++
						continue
					}
					if deliver(ctx, st, pending, d, eid, ev) == nil {
						told++
					} else {
						trying++
					}
				}
			}
			tlog(ctx, st, eid, "resolved", "", "", ev.Name+" ("+toldCount(told, trying, dropped)+")", 0)
		} else if stt.State == "firing" {
			tlog(ctx, st, eid, "resolved", "", "", recoveryTitle(stt), 0)
		} else if stt.State == "pending" && stt.Late {
			tlog(ctx, st, eid, "resolved", "", "", "it closed while its alert waited, so nothing was sent", 0)
		}
		forgetTimelineState(eid)
		_ = st.DeleteNotifyState(ctx, eid)
	}

	// --- new / pending -> firing, then escalation, reminders and acknowledged notices ---
	now := time.Now()
	for _, p := range problems {
		sev := atoi(p.Severity)
		if sev < 2 { // below Warning never alerts
			continue
		}
		t := targets[p.ObjectID]
		hostID, hostName := "", ""
		if len(t.Hosts) > 0 {
			hostID, hostName = t.Hosts[0].HostID, t.Hosts[0].Name
		}
		itemID := ""
		if len(t.Items) > 0 {
			itemID = t.Items[0].ItemID
		}
		groups := hostGroups[hostID]
		route := hostRoute{groups: groups, tags: hostTags[hostID]}
		alertable := isAlertable(t, hiddenHosts, hiddenItems, acked, p.EventID)
		if mw, held := inMaint[hostID]; held {
			alertable = false // in a maintenance window: alerted once it ends, if still open
			if _, known := states[p.EventID]; known {
				tlogMaintenance(ctx, st, p.EventID, mw.Name)
			}
		}
		_, isAcked := acked[p.EventID]
		isNoData := strings.Contains(t.Expression, "nodata(")
		kitWhy := ""
		if k, isKit := kitHere[hostID]; isKit && isNoData {
			// A field kit away is expected: its not reporting alerts only when it went quiet for a
			// reboot and hasn't come back, or its probe stopped while it checks in (kitquiet.go).
			if kitWhy = k.alertWhy(atoi64(p.Clock), now.Unix()); kitWhy == "" {
				alertable = false
			}
		}

		stt, seen := states[p.EventID]
		// Its sensor is gone from the device: Zabbix never checks it again, so the problem stays open
		// until the sensor is deleted. It never alerts; a fired alert is closed with the reason.
		// A stopped service's sensor stays on (lost means stopped there); one that only read briefly
		// is a name listed for a moment after a reboot: switched off, it is gone like any other.
		brief := false
		if !goneTarget(t, gone) && goneTarget(t, lost) && len(t.Items) == 1 && lostMeansStopped(t.Items[0].Key) &&
			briefly(ctx, zbx, itemID, now) && switchOffArtifact(ctx, st, zbx, logger, itemID) {
			it := lost[itemID]
			it.Status = "1"
			gone[itemID] = it
			brief = true
		}
		if goneTarget(t, gone) {
			if !seen || stt.State == "pending" || stt.State == "firing" {
				closeGone(ctx, st, logger, dests, deliveries, pending, p, stt, seen, gone[itemID], brief, hostID, hostName, groups, publicURL, now.In(loc))
			}
			continue
		}
		if seen && stt.State == stateGone {
			// Its sensor is back: from here on an alert like any other, if it stays open.
			_ = st.DeleteNotifyState(ctx, p.EventID)
			_ = st.UpsertNotifyState(ctx, store.NotifyState{
				EventID: p.EventID, HostID: hostID, ItemID: itemID, HostName: hostName, Name: p.Name,
				Severity: sev, State: "pending", FirstSeen: now.Unix(), IncidentStart: now.Unix(), Recovery: recoveryOf(p),
			})
			continue
		}
		// The incident began when Zabbix raised this problem - or earlier, if it took over from an alert
		// on the same sensor at another severity.
		start := stt.IncidentStart
		if start == 0 {
			start = atoi64(p.Clock)
		}
		if s := inherited[hostID+"|"+itemID]; s > 0 && (start == 0 || s < start) {
			start = s
			if seen && stt.IncidentStart != start {
				stt.IncidentStart = start
				_ = st.UpsertNotifyState(ctx, stt)
			}
		}
		if !seen {
			late := heardLate(p, lastRead)
			_ = st.UpsertNotifyState(ctx, store.NotifyState{
				EventID: p.EventID, HostID: hostID, ItemID: itemID, HostName: hostName, Name: p.Name,
				Severity: sev, State: "pending", FirstSeen: now.Unix(), IncidentStart: start, Recovery: recoveryOf(p), Late: late,
			})
			if late {
				logger.Info("notifier: problem heard of late, its alert waits to see if it is over", "event", p.EventID, "host", hostName, "name", p.Name, "began", p.Clock)
				tlog(ctx, st, p.EventID, "late", "", "", notify.FormatDuration(now.Unix()-atoi64(p.Clock)), 0)
			}
			continue
		}
		if r := recoveryOf(p); r != stt.Recovery { // an alert from before the sentences existed, or a template change
			stt.Recovery = r
			_ = st.UpsertNotifyState(ctx, stt)
		}
		if stt.State == "baseline" {
			continue
		}
		hv := masters.hold(hostID, masterRefs(t), atoi64(p.Clock), now.Unix())

		if stt.State == "pending" {
			if !alertable {
				continue // acked/hidden/paused: keep waiting quietly
			}
			// Held by a master that is down (or yet to report, or just back and settling): stay
			// pending. Once a down master is back, wait out the alert delay again, so readings that
			// settle as the device (or probe) reconnects don't alert on the way.
			if hv.held {
				if hv.settling {
					logger.Debug("notifier: alert waits for its master's settle window", "event", p.EventID, "host", hostName, "name", p.Name, "by", hv.by)
				}
				if hv.down && stt.HeldAt != now.Unix() {
					if stt.HeldAt == 0 {
						logger.Info("notifier: alert held while its master sensor is down", "event", p.EventID, "host", hostName, "name", p.Name, "by", hv.by)
						tlog(ctx, st, p.EventID, "held", "", "", hv.by, 0)
					}
					stt.HeldAt = now.Unix()
					_ = st.UpsertNotifyState(ctx, stt)
				}
				continue
			}
			if stt.HeldAt > 0 && now.Unix()-stt.HeldAt < grace {
				continue
			}
			// Heard of late: a probe's stored readings, delivered as it reconnected, open problems that
			// the next live check closes. It waits the settle window from when Argus first saw it, and
			// alerts only if it is still open then.
			if stt.Late && now.Unix()-stt.FirstSeen < lateWait {
				continue
			}
			// A sensor its discovery just found that never ran long (a Windows service) waits for the
			// next discovery round: a name listed for a moment after a reboot is dropped then, and
			// never alerts (above). A real one alerts once the wait is over.
			if len(t.Items) == 1 && t.Items[0].Flags == "4" && lostMeansStopped(t.Items[0].Key) &&
				now.Sub(time.Unix(stt.FirstSeen, 0)) < artifactHold && briefly(ctx, zbx, itemID, now) {
				logger.Debug("notifier: a young sensor's alert waits for its discovery", "event", p.EventID, "host", hostName, "name", p.Name)
				continue
			}
			// A "no data" trigger already waited its own period (that IS its flap guard), so it alerts
			// straight away instead of sitting out the alert delay too - as do Argus-raised problems,
			// which only exist after failed checks (a sensor) or Zabbix's retries (an interface).
			if now.Sub(time.Unix(stt.FirstSeen, 0)) < flapDelay && !isNoData && !isSynthetic(p.EventID) {
				continue // still within the flap-debounce window
			}
			if !anyServes(dests, route, sev) {
				continue // nobody serves this site+severity yet; stay pending so it alerts once someone does
			}
			// A "no data" alert's incident really began when the data stopped.
			if isNoData && itemID != "" {
				if items, e := zbx.ItemsByIDs(ctx, []string{itemID}); e == nil {
					if lc := atoi64(items[itemID].LastClock); lc > 0 && lc < start {
						start = lc
					}
				}
			}
			firedAt := now.Unix()
			stt = store.NotifyState{
				EventID: p.EventID, HostID: hostID, ItemID: itemID, HostName: hostName, Name: p.Name,
				Severity: sev, State: "firing", FirstSeen: stt.FirstSeen, FiredAt: &firedAt, IncidentStart: start,
				Recovery: stt.Recovery,
			}
			_ = st.UpsertNotifyState(ctx, stt)
			tlog(ctx, st, p.EventID, "opened", "", "", severityName(sev)+": "+p.Name, start)
		}

		// Firing. Acknowledging stops escalation and reminders; the channels that already got the alert
		// are told once who took it, and hear again if it's un-acknowledged and still open.
		if isAcked {
			if !stt.AckNotified {
				if len(deliveries[p.EventID]) > 0 {
					ev := notify.Event{
						Kind: "ack", Severity: sev, State: severityState(sev),
						Host: hostName, Name: p.Name, Site: primarySite(groups), Groups: groups, When: now.In(loc),
						OpenURL: OpenLink(publicURL, hostID, itemID),
					}
					ev.AckBy, ev.AckNote = ackBy(ctx, st, p.EventID)
					told, trying := 0, 0
					for _, d := range dests {
						if _, got := deliveries[p.EventID][d.key]; got && !d.quietFor(sev) {
							if deliver(ctx, st, pending, d, p.EventID, ev) == nil {
								told++
							} else {
								trying++
							}
						}
					}
					tlog(ctx, st, p.EventID, "ack_told", "", "", toldCount(told, trying, 0), 0)
				}
				stt.AckNotified = true
				_ = st.UpsertNotifyState(ctx, stt)
			}
			continue
		}
		if stt.AckNotified {
			stt.AckNotified = false
			_ = st.UpsertNotifyState(ctx, stt)
		}
		if !alertable || hv.held {
			continue // hidden, paused or held by a down master: no escalation or reminders meanwhile
		}

		plan := planDeliveries(dests, deliveries[p.EventID], route, sev, incidentStart(stt), firedAtOf(stt), now.Unix())
		if len(plan) == 0 {
			continue
		}
		value, units := reading(ctx, zbx, itemID, isNoData, now.In(loc))
		if r, ok := synth.readings[p.EventID]; ok {
			value, units = r, "" // Zabbix's reason says more than the sensor's stale value
		}
		if kitWhy != "" {
			value = withReason(value, kitWhy)
		}
		base := notify.Event{
			Kind: "problem", Severity: sev, State: severityState(sev),
			Host: hostName, Name: p.Name, Site: primarySite(groups), Groups: groups, When: time.Unix(atoi64(p.Clock), 0).In(loc),
			Value: value, Threshold: formatThreshold(parseThreshold(t.Expression), units),
			OpenURL: OpenLink(publicURL, hostID, itemID), AckURL: AckLink(publicURL, secret, p.EventID),
			ChartPNG: alertChart(ctx, zbx, itemID, severityState(sev)),
		}
		base.Note, base.NoteBy = noteFor(notes, itemID, p.EventID)
		base.Behind = masters.behindFor(hostID, masterRefs(t), hostNames)
		if len(t.Items) > 0 {
			base.Vendor = vendorLine(vendors.wordForKey(t.Items[0].Key), loc)
			if rb := runbooks.find(hostID, t.Items[0].ItemID, t.Items[0].Key); rb != nil {
				base.Runbook = rb.Text
			}
		}
		if info, ok := sites[siteOf(groups)]; ok {
			key := ""
			if len(t.Items) > 0 {
				key = t.Items[0].Key
			}
			base.Call = callLines(info, hostID, key)
		}
		for _, pd := range plan {
			if pd.reminder && pending[pendingKey(p.EventID, pd.dest.key)] {
				continue // its alert is still waiting in the outbox: a reminder behind it says nothing new
			}
			ev := base
			if !pd.dest.call {
				ev.Call = nil
			}
			if !pd.dest.runbook {
				ev.Runbook = ""
			}
			row := pd.row
			if pd.reminder {
				ev.Kind = "reminder"
				ev.Reminder = row.Reminders + 1
				ev.SinceSecs = now.Unix() - incidentStart(stt)
				row.Reminders++
			} else {
				row = store.NotifyDelivery{EventID: p.EventID, Kind: pd.dest.kind, ChannelID: pd.dest.id, FirstSent: now.Unix()}
			}
			err := deliver(ctx, st, pending, pd.dest, p.EventID, ev)
			switch {
			case err != nil:
				tlog(ctx, st, p.EventID, "send_failed", "", pd.dest.label, retryNote(err), 0)
			case pd.reminder:
				tlog(ctx, st, p.EventID, "reminder", "", pd.dest.label, fmt.Sprintf("reminder %d", ev.Reminder), 0)
			case pd.dest.delay > 0:
				tlog(ctx, st, p.EventID, "escalated", "", pd.dest.label, fmt.Sprintf("its Notify after is %s", fmtMinutesGo(pd.dest.delay/60)), 0)
			default:
				tlog(ctx, st, p.EventID, "alerted", "", pd.dest.label, "", 0)
			}
			row.Severity = sev
			row.LastSent = now.Unix()
			_ = st.UpsertNotifyDelivery(ctx, row)
		}
	}

	// Notes on sensors that are OK again clear once they've stayed OK for the grace (after their
	// RESOLVED above went out with them). Skipped when the triggers couldn't be read.
	if terr == nil {
		sweepSensorNotes(ctx, st, notes, problems, targets, grace, now.Unix())
	}
}

// heardLate reports whether Argus hears of a problem well after it began: it began more than
// lateSlackSecs before the previous read of the problem list (lastRead) and wasn't in it. Zabbix then
// only just got its readings, as a probe (or an agent) that couldn't reach the core sent what it had
// stored. Argus's own problems are dated by Argus, never late; with no previous read nothing is.
func heardLate(p zabbix.Problem, lastRead int64) bool {
	if lastRead == 0 || isSynthetic(p.EventID) {
		return false
	}
	c := atoi64(p.Clock)
	return c > 0 && c < lastRead-lateSlackSecs
}

// plannedDelivery is one send the notifier owes a destination this tick: the alert itself (the
// channel's "notify after" is up) or a reminder (its "remind every" is up since the last send).
type plannedDelivery struct {
	dest     notifyDest
	reminder bool
	row      store.NotifyDelivery // the existing delivery (reminders)
}

// planDeliveries decides who hears about an open, unacknowledged, alertable problem this tick.
//
//   - A destination that serves the host's site and severity gets the alert once the incident has been
//     open for its "notify after" delay (never before the problem went live, i.e. passed the alert
//     delay). A destination created after that moment doesn't get it: adding a channel isn't a reason
//     to replay every open problem at it. A destination that got the alert at another severity
//     (the incident escalated or eased on the same sensor) gets the new one straight away.
//   - A destination that already has the alert at this severity gets a reminder once the next gap of
//     its reminder schedule (reminderGap) has passed since its last send, if the problem is at or above
//     its "remind for" severity.
func planDeliveries(dests []notifyDest, got map[string]store.NotifyDelivery, h hostRoute, sev int, start, firedAt, now int64) []plannedDelivery {
	var out []plannedDelivery
	for _, d := range dests {
		if !d.serves(h, sev) || d.quietFor(sev) {
			continue // a destination in quiet hours hears of it later, if it is still open then
		}
		row, has := got[d.key]
		if has && row.Severity == sev {
			if d.repeat > 0 && sev >= d.remSev && now-row.LastSent >= reminderGap(d.repeat, row.Reminders) {
				out = append(out, plannedDelivery{dest: d, reminder: true, row: row})
			}
			continue
		}
		if !has {
			due := start + d.delay
			if due < firedAt {
				due = firedAt
			}
			if now < due || d.created > due {
				continue
			}
		}
		out = append(out, plannedDelivery{dest: d})
	}
	return out
}

// maxReminderGap is the longest wait between two reminders: once the gaps reach it, a day apart.
const maxReminderGap = 24 * 60 * 60

// reminderGap is how long after its last send a channel's next reminder is due, when it has sent
// `sent` reminders so far: the channel's first gap, then twice as long each time, at most a day. A
// problem nobody takes keeps being repeated, less and less often, instead of filling the channel: a
// 1 h first gap reminds after 1, 2, 4, 8 and 16 hours, then daily. A new severity starts it over.
func reminderGap(first int64, sent int) int64 {
	gap := first
	for i := 0; i < sent && gap < maxReminderGap; i++ {
		gap *= 2
	}
	return min(gap, maxReminderGap)
}

// firedAtOf is when an alert went live (0 when it never did).
func firedAtOf(stt store.NotifyState) int64 {
	if stt.FiredAt != nil {
		return *stt.FiredAt
	}
	return 0
}

// anyServes reports whether any destination serves a host's site, tags and severity, whatever its delay.
func anyServes(dests []notifyDest, h hostRoute, sev int) bool {
	for _, d := range dests {
		if d.serves(h, sev) {
			return true
		}
	}
	return false
}

// backfillDeliveries runs once, when per-channel delivery tracking first starts: alerts already firing
// were sent to every channel that matched their site and severity, so they are recorded as delivered
// there - which is where their reminders and recovery must go.
func backfillDeliveries(ctx context.Context, st *store.Store, states map[string]store.NotifyState, dests []notifyDest, hostGroups map[string][]string) {
	for eid, stt := range states {
		if stt.State != "firing" {
			continue
		}
		at := firedAtOf(stt)
		if at == 0 {
			at = stt.FirstSeen
		}
		for _, d := range dests {
			if d.serves(hostRoute{groups: hostGroups[stt.HostID]}, stt.Severity) {
				_ = st.UpsertNotifyDelivery(ctx, store.NotifyDelivery{
					EventID: eid, Kind: d.kind, ChannelID: d.id, Severity: stt.Severity, FirstSent: at, LastSent: at,
				})
			}
		}
	}
}

// reading is an alert's current value for the message - the sensor's last value with its units or, for
// a "no data" alert, how long data has been missing ("No data for 4m (since 00:56)") - and the
// sensor's units, for the threshold.
// recoveryTag is the trigger tag that holds a RESOLVED message's sentence ("GitHub answers again from
// this site"): every trigger in an Argus template has one (TestTriggersSayHowTheyRecover).
const recoveryTag = "argus.recovery"

// recoveryOf is a problem's recovery sentence, from its tags ("" without one).
func recoveryOf(p zabbix.Problem) string {
	for _, t := range p.Tags {
		if t.Tag == recoveryTag {
			return strings.TrimSpace(t.Value)
		}
	}
	return ""
}

// recoveryTitle names what came back in a RESOLVED message: the sentence the trigger carries, the
// obvious one for Argus's own problems (a sensor collecting again, an agent reachable again), and
// "Back to normal: <the problem>" for a trigger from outside Argus's templates.
func recoveryTitle(stt store.NotifyState) string {
	if stt.Recovery != "" {
		return stt.Recovery
	}
	if isSynthetic(stt.EventID) {
		if label, ok := strings.CutSuffix(stt.Name, " stopped collecting"); ok {
			if strings.HasSuffix(label, " checks") { // a collector: "HTTP checks", "DNS checks"
				return label + " are collecting again"
			}
			return label + " is collecting again"
		}
		if up := interfaceUpName(stt.Name); up != "" {
			return up
		}
		if up := controllerUpName(stt.Name); up != "" {
			return up
		}
	}
	return "Back to normal: " + stt.Name
}

func reading(ctx context.Context, zbx *zabbix.Client, itemID string, noData bool, now time.Time) (string, string) {
	if itemID == "" {
		return "", ""
	}
	items, err := zbx.ItemsByIDs(ctx, []string{itemID})
	if err != nil {
		return "", ""
	}
	it, ok := items[itemID]
	if !ok {
		return "", ""
	}
	if noData {
		return noDataSince(atoi64(it.LastClock), now), ""
	}
	why := collectorReason(ctx, zbx, it.HostID, it.Key, it.LastValue)
	if r, ok := reachabilityReading(it.Key, it.LastValue); ok {
		return withReason(r, why), ""
	}
	if why != "" {
		return withReason(it.LastValue, why), ""
	}
	return notify.FormatReading(it.LastValue, it.Units), it.Units
}

// reachabilityReading words a 1/0 reachability reading (ping, a collector's "reachable"), which reads
// as nothing on its own. ok is false for any other sensor or value.
// nodataOn reports whether a trigger expression (expanded: "nodata(/host/key,30m)") has a nodata()
// on this item key: the trigger fires because the sensor stopped reporting. A key's own commas sit
// inside its brackets, so the key ends at the first comma outside them.
func nodataOn(expr, key string) bool {
	for rest := expr; ; {
		i := strings.Index(rest, "nodata(/")
		if i < 0 {
			return false
		}
		rest = rest[i+len("nodata(/"):]
		slash := strings.IndexByte(rest, '/')
		if slash < 0 {
			return false
		}
		k, depth := rest[slash+1:], 0
		end := len(k)
		for j, c := range k {
			if c == '[' {
				depth++
			} else if c == ']' {
				depth--
			} else if (c == ',' || c == ')') && depth == 0 {
				end = j
				break
			}
		}
		if k[:end] == key {
			return true
		}
		rest = k
	}
}

func reachabilityReading(key, value string) (string, bool) {
	if r, ok := runningReading(key, value); ok {
		return r, true
	}
	if !isReachabilityKey(key) {
		return "", false
	}
	up, down := "Reachable", "Not reachable"
	if key == defaultMasterKey {
		up, down = "Replying to ping", "No reply to ping"
	}
	switch strings.TrimSpace(value) {
	case "0":
		return down, true
	case "1":
		return up, true
	}
	return "", false
}

// formatThreshold gives a parsed threshold (">600") the sensor's units, scaled the way its reading is
// (">600 s", ">90 %", ">1 GB"), so the two read alike.
func formatThreshold(th, units string) string {
	if th == "" || units == "" {
		return th
	}
	i := strings.IndexFunc(th, func(r rune) bool { return r != '<' && r != '>' && r != '=' })
	if i <= 0 {
		return th
	}
	return th[:i] + notify.FormatReading(th[i:], units)
}

// ackBy names who acknowledged an event, with their note, for the acknowledged notice. An ack from the
// signed link in an alert has no user behind it.
func ackBy(ctx context.Context, st *store.Store, eventID string) (string, string) {
	by, note, err := st.AckInfo(ctx, eventID)
	if err != nil {
		return "", ""
	}
	if by == 0 {
		return "the link in an alert", note
	}
	u, err := st.UserByID(ctx, by)
	if err != nil {
		return "", note
	}
	if name := strings.TrimSpace(u.Name + " " + u.Surname); name != "" {
		return name, note
	}
	return u.Email, note
}

// isAlertable reports whether a problem should notify: not on a hidden/paused host, not with
// all its sensors hidden, and not acknowledged. Mirrors handleProblems' filtering.
func isAlertable(t zabbix.TriggerTarget, hiddenHosts, hiddenItems, acked map[string]*int64, eventID string) bool {
	if len(t.Hosts) == 0 {
		return false
	}
	h := t.Hosts[0]
	if _, hidden := hiddenHosts[h.HostID]; hidden || h.Status == "1" {
		return false
	}
	if _, isAcked := acked[eventID]; isAcked {
		return false
	}
	if len(t.Items) > 0 {
		allHidden := true
		for _, it := range t.Items {
			if _, ok := hiddenItems[it.ItemID]; !ok {
				allHidden = false
				break
			}
		}
		if allHidden {
			return false
		}
	}
	return true
}

// channelMatches reports whether a channel scoped to `sites` (host-group names; empty = all sites) with
// severity floor `min` should receive a problem in `groups` at severity `sev`: the floor must be at or
// below the severity, and either the channel serves all sites or one of its sites is among the host's
// groups. Shared by global and personal channel routing.
func channelMatches(sites []string, min int, groups []string, sev int) bool {
	if min > sev {
		return false
	}
	if len(sites) == 0 {
		return true
	}
	for _, s := range sites {
		for _, g := range groups {
			if siteCovers(s, g) {
				return true
			}
		}
	}
	return false
}

// siteCovers reports whether a channel's site scope `s` covers host-group `g`: an exact match, or `g`
// nested under `s`. Zabbix host groups are '/'-hierarchical, so a probe's root ("site1") covers every
// subgroup under it ("site1/Infrastructure", "site1/Network", …).
func siteCovers(s, g string) bool {
	return g == s || strings.HasPrefix(g, s+"/")
}

// matchingUserChannels returns the personal channels that serve a host's groups and severity.
func matchingUserChannels(channels []store.UserNotifyChannel, groups []string, sev int) []store.UserNotifyChannel {
	var out []store.UserNotifyChannel
	for _, c := range channels {
		if channelMatches(c.Sites, c.MinSeverity, groups, sev) {
			out = append(out, c)
		}
	}
	return out
}

// sendGlobal delivers ev to one global channel and records the outcome on the channel (the
// Notifications cards show "last sent" / "last failure"), so a broken webhook or SMTP password is
// visible in the UI rather than only in the core's log. An email channel set to deliver to registered
// users is fanned out to each active user's address. st may be nil in tests.
func sendGlobal(ctx context.Context, st *store.Store, c store.NotifyChannel, users []userRecipient, ev notify.Event, logger *slog.Logger) error {
	var err error
	if c.Type == "email" && c.Config["recipients"] == "users" {
		err = sendEmailToUsers(ctx, c, users, ev, logger)
	} else {
		err = notify.Send(ctx, toNotifyChannel(c), ev)
		if err != nil {
			logger.Warn("notifier: send failed", "channel", c.Name, "type", c.Type, "kind", ev.Kind, "err", err)
		}
	}
	if st != nil {
		if rerr := st.RecordNotifyDelivery(ctx, c.ID, err); rerr != nil {
			logger.Warn("notifier: record delivery", "channel", c.Name, "err", rerr)
		}
	}
	return err
}

// sendEmailToUsers delivers ev to each active user's registered email as a separate, private message
// (one recipient per send, so no address is exposed to the others). A user limited to some sites gets
// only what is theirs (userRecipient.reaches). It attempts every recipient and returns an error only
// when none succeeded, so one bad address doesn't suppress the rest - the channel's health line then
// flags a failure only on a total outage.
func sendEmailToUsers(ctx context.Context, c store.NotifyChannel, users []userRecipient, ev notify.Event, logger *slog.Logger) error {
	if len(users) == 0 {
		return fmt.Errorf("email: no active users to deliver to")
	}
	var emails []string
	for _, u := range users {
		if u.reaches(ev) {
			emails = append(emails, u.email)
		}
	}
	if len(emails) == 0 {
		return nil // nobody who may see this host (or notice): not a delivery failure
	}
	nc := toNotifyChannel(c)
	cfg := make(map[string]string, len(nc.Config)+1)
	for k, v := range nc.Config {
		cfg[k] = v
	}
	nc.Config = cfg
	var firstErr error
	sent := 0
	for _, addr := range emails {
		cfg["to"] = addr
		if err := notify.Send(ctx, nc, ev); err != nil {
			logger.Warn("notifier: send failed", "channel", c.Name, "type", "email", "to", addr, "kind", ev.Kind, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sent++
	}
	if sent == 0 {
		return firstErr
	}
	return nil
}

// sendPersonal delivers ev to one personal (per-user) channel, recording the outcome on the channel so
// its owner sees their own delivery health. Reuses the leaf notify.Send with the channel's own config.
func sendPersonal(ctx context.Context, st *store.Store, c store.UserNotifyChannel, ev notify.Event, logger *slog.Logger) error {
	err := notify.Send(ctx, notify.Channel{ID: c.ID, Type: c.Type, Name: "personal", Enabled: c.Enabled, Config: c.Config, PublicOnly: true}, ev)
	if err != nil {
		logger.Warn("notifier: personal send failed", "channel", c.ID, "user", c.UserID, "type", c.Type, "kind", ev.Kind, "err", err)
	}
	if st != nil {
		if rerr := st.RecordUserNotifyDelivery(ctx, c.ID, err); rerr != nil {
			logger.Warn("notifier: record personal delivery", "channel", c.ID, "err", rerr)
		}
	}
	return err
}

func toNotifyChannel(c store.NotifyChannel) notify.Channel {
	return notify.Channel{ID: c.ID, Type: c.Type, Name: c.Name, Enabled: c.Enabled, Config: c.Config}
}

var thresholdRe = regexp.MustCompile(`([<>]=?)\s*([0-9]+(?:\.[0-9]+)?)`)

// incidentStart is when the incident behind a notifier state began: its recorded start, or - for rows
// from before that was tracked - when Argus first saw the problem.
func incidentStart(stt store.NotifyState) int64 {
	if stt.IncidentStart > 0 {
		return stt.IncidentStart
	}
	return stt.FirstSeen
}

// sensorSuccessor returns the open problem that sits on the same host and sensor as this closed one at
// a different severity - a band trigger escalating (warning -> high) or easing (high -> warning), which
// must not read as a recovery - or "" when there is none.
func sensorSuccessor(stt store.NotifyState, problems []zabbix.Problem, targets map[string]zabbix.TriggerTarget) string {
	if stt.HostID == "" || stt.ItemID == "" {
		return ""
	}
	for _, p := range problems {
		if p.EventID == stt.EventID || atoi(p.Severity) == stt.Severity || atoi(p.Severity) < 2 {
			continue
		}
		t := targets[p.ObjectID]
		if len(t.Hosts) == 0 || t.Hosts[0].HostID != stt.HostID {
			continue
		}
		for _, it := range t.Items {
			if it.ItemID == stt.ItemID {
				return p.EventID
			}
		}
	}
	return ""
}

// noDataSince renders a "no data" alert's reading: how long data has been missing and since when,
// as a time today or a date + time otherwise ("No data for 4m (since 00:53)"). lastClock 0 = never.
func noDataSince(lastClock int64, now time.Time) string {
	if lastClock <= 0 {
		return "No data received yet"
	}
	t := time.Unix(lastClock, 0).In(now.Location())
	since := t.Format("Jan 2 15:04")
	if y1, m1, d1 := t.Date(); y1 == now.Year() && m1 == now.Month() && d1 == now.Day() {
		since = t.Format("15:04")
	}
	return "No data for " + notify.FormatDuration(now.Unix()-lastClock) + " (since " + since + ")"
}

// parseThreshold pulls a best-effort threshold (e.g. ">90") from a trigger expression.
// Complex expressions may not match, in which case it returns "" and the value shows alone.
func parseThreshold(expr string) string {
	m := thresholdRe.FindStringSubmatch(expr)
	if m == nil {
		return ""
	}
	return m[1] + m[2]
}

func primarySite(groups []string) string {
	if len(groups) > 0 {
		return groups[0]
	}
	return ""
}
