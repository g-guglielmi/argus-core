<p align="center">
  <img src="argus/web/public/argus-logo.png" alt="Argus" width="150" />
</p>

# Argus - Monitoring Cockpit over Zabbix

A self-hosted, **PRTG-style monitoring web app** layered on [Zabbix 7.0](https://www.zabbix.com/).
Zabbix handles collection, transport, and buffering; Argus owns the **UI, authentication,
and notifications** - a single distroless container (Go backend + embedded React SPA,
SQLite state, no external dependencies beyond a running Zabbix).

## Downloads

- **Core VM image** (`argus-core-vm.ova`, `.qcow2`, `.vhd.gz`), for a new core or for a restore
  after a disaster: the first line of [the latest release](https://github.com/g-guglielmi/argus-core/releases/latest)
  links the current image. The image has releases of its own, `core-vm/vX.Y.Z`, listed with
  [the others](https://github.com/g-guglielmi/argus-core/releases?q=core-vm&expanded=true).
  Restoring a backup onto it: [docs/backup-and-restore.md](docs/backup-and-restore.md).
- **Probe VM image and the DietPi installer**:
  [argus-probe releases](https://github.com/g-guglielmi/argus-probe/releases).

## Screenshots

The **Sites & hosts** tree - every site, host, and its health at a glance, with a live
latency sparkline per host:

![Sites and hosts tree](docs/screenshots/sites-and-hosts.png)

**A host's sensors, PRTG-style** - curated sensors grouped by category (ports, PoE, uplink,
temperature, …), each with its live value, a trend sparkline, priority, and last check;
active problems surface inline with one-click acknowledge:

![Host sensors](docs/screenshots/host-sensors.png)

**Per-sensor charts** - expand any channel group for an overlaid, multi-series chart (here,
every drive's temperature on a NAS) across 2h → 1Y with drag-to-zoom:

![Sensor chart](docs/screenshots/sensor-chart.png)

**Overview** - the cross-site "what needs attention right now" list, each problem shown with
its reason and trend:

![Overview](docs/screenshots/overview.png)

**Add a device** - pick a device class and Argus starts from the sensors a device of that
kind usually has; add whatever else it is from one list, each block of sensors a row with its
own settings (here, an AdGuard Home box that is also a Linux server, with a web check):

![Add a device](docs/screenshots/add-device.png)

> Screenshots use generic placeholder data.

**What it does today (v0.9.8):**

- **Monitoring tree** - site → host → sensor, grouped by Zabbix host group and ordered by hand
  (drag a row, or use the arrows), with curated "key sensor" views, live values, inline sparklines,
  and per-sensor uPlot charts (2h/2d/1M/3M/6M/1Y with drag-to-zoom; traffic charts show the total
  moved over the range). Charts mark what happened in their range: changes to the host and the
  sensor, acknowledgements, journal entries, maintenance windows and restarts.
- **States** - acknowledge (with expiry + undo), pause (stops Zabbix collection), hide
  (Argus-side suppression), each with duration picker and auto-expiry. Host-level states
  inherit to sensors.
- **Runbook notes** - what to do when a sensor is in trouble, for that sensor or every sensor of its
  kind on hosts of its class: shown under the problem and sent with its alerts on the channels you pick.
- **Sensor notes** - leave a note on a sensor in trouble ("ISP ticket 4471 open, technician on site
  at 14:00"): it shows with the sensor in the lists, on the host page and on the status pages, goes
  out with its alerts, reminders and RESOLVED, and clears itself once the sensor is OK again. The
  incident history keeps it.
- **Overview** - cross-site active-problem list, deep-linked to the tree, with a six-chip
  status summary (OK / Warning / Error / Acknowledged / Paused / Hidden).
- **Notifications** - Argus-native alerting engine (Microsoft Teams, Slack, Discord, Telegram, email,
  ntfy, Gotify, Pushover and a generic JSON webhook) with an
  adjustable alert delay (60 s by default), per-channel escalation ("notify after") and
  reminders until acknowledged (backing off: 1 h, 2 h, 4 h... then daily; an alert on a sensor gone
  from the device is closed with the reason instead), acknowledged notices and
  recoveries that say what came back ("GitHub answers again from this site"), opt-in system notices (updates available, self-update results, finished scans, failing channels, a probe not reporting to Argus), rich messages (status icons,
  value + threshold, 2-hour trend graph, deep-links, one-click acknowledge). Shared channels are admin-managed;
  each user can also add their **own** Telegram, Discord, Teams, Slack, ntfy or Pushover in Account
  settings (sent only to addresses on the internet), and an email
  channel can fan out to every registered user's address.
- **Heartbeat** - Argus pings an outside monitor (healthchecks.io, an Uptime Kuma push monitor)
  once a minute while it is healthy end to end, so you hear about it when Argus itself stops.
- **Backups** - the core VM backs itself up every day (Argus's database, the Zabbix database, and the
  configuration, keys and certificates), keeps the newest archives, encrypts them and exports them to
  SMB, NFS, rsync over SSH or S3; one command restores it all onto a new core
  ([docs/backup-and-restore.md](docs/backup-and-restore.md)).
- **Maintenance windows and quiet hours** - recurring or one-off windows (sites or hosts) during
  which alerts wait for planned work and whatever is still wrong is alerted afterwards, as a list or a
  month calendar, with a personal calendar feed for Outlook or Google Calendar; and per-user
  quiet hours for personal channels, letting only the serious problems through at night.
- **Uptime targets** - a guaranteed uptime per month for a site's hosts or one host: the downtime still
  allowed, an alert before the target is missed, met or missed in reports and on status pages.
- **Uptime** - 24 h, 7 day and 30 day uptime per host (on its master sensor, else its ping) and
  per up/down sensor, a strip of the last checks and a bar per day; status pages show their hosts'
  30-day uptime and the ones under 100%.
- **Multi-step web checks** - "can I log in to the portal", end to end: steps the probe runs in order
  with cookies kept (open the page, post the form, check what comes back), the step that failed and why.
- **Domain expiry** - the days until each domain a host's web checks name (or that you type on it)
  stops being registered, read once a day from its registry (RDAP, or WHOIS for registries like .it).
- **Web checks** - the HTTP/HTTPS sensor set requests each URL you list (any host, subdomain or path) once a
  minute from the probe: the status code, text the page must have, the response time and the days its
  certificate has left, with why when it isn't up ([docs/hosts/README.md](docs/hosts/README.md)).
- **Push sensors** - a backup, a cron job or a scheduled task calls its own secret URL when it runs,
  with ok or fail and a message, or mails its result to a mailbox Argus reads (IMAP or Microsoft 365,
  read-only); Argus raises an error for a failed run and a warning, then an error, when the job is late
  or didn't run ([docs/push-sensors.md](docs/push-sensors.md)).
- **Incident history** - what went wrong and when, per host and across the fleet, each incident opening
  onto its timeline (who was alerted, escalated to and reminded, and when; acknowledgements and notes): start, duration,
  who acknowledged it, the note left on the sensor and the reason the device's collector gave, over
  24 h to 90 days, by probe and group too. Hidden sensors' incidents are left out unless you ask for
  them. Export the list as CSV.
- **PDF reports** - tick the sites, hosts and sensors a report covers and a period (the last 7 or 30
  days, last month, this month, or any days up to a year), and get a PDF: the uptime against your
  target, the downtime and the problems, then each host with its days, its problems (who
  acknowledged them and why) and its sensors' charts with their min, average, max and 95th
  percentile. Save it, email it now, or have it emailed every day, week or month; your logo goes on
  its first page.
- **Host tabs** - a host's page has **Sensors**, **Device**, **History**, **Journal** and **Changes**,
  each with its count. **Device** shows what Argus reads from the device (model, serial, firmware or
  OS, IP, MAC, with copy buttons), your asset tag and location, its links ("Web UI", "UniFi
  controller", "SSH", filled in from the host), tags, and what uses it (groups, probe, status pages,
  maintenance windows, the channels its alerts reach). The **Journal** keeps lasting notes on the host
  (a part replaced, a move, a ticket) for as long as it exists.
- **Upstream devices** - Argus knows what each host is plugged into, from the UniFi controller (a
  switch's or access point's uplink, and the switch port of every wired client it sees), from the
  hypervisor a VM runs on (an XCP-NG pool's VMs, matched by their network cards), or set by hand. While a switch is down, the hosts behind it wait: you get one alert for the switch, naming the
  hosts behind it, instead of one per access point and camera. The Device tab shows the path
  (gateway › switch port 24 › this host).
- **Speedtest and common SaaS** - two sensor sets for a site's probe: the site's internet speed, latency,
  jitter and latency while busy (bufferbloat) every few hours, with its public address and provider,
  against Cloudflare's speed test or, once you accept Ookla's terms, Ookla's (with packet loss); and
  whether Microsoft 365, Google, AWS, Zoom and other cloud
  services (or your own) answer from the site, and how fast, every 2 minutes, with the vendor's own
  word beside them where it publishes one (an incident open, or none: then it's only this site).
- **Import** - hosts from a spreadsheet (CSV) or straight from PRTG (a read-only API key: probes
  mapped to Argus probes, groups and tags kept, the class guessed from the PRTG sensors). Argus
  checks every row first (class, site, probe, already monitored, the inputs a class needs) and lets
  you fix a bad cell in place before anything is created.
- **Site info and who to call** - each site keeps its address, its contacts and its internet lines
  (provider, circuit, support number, speed), each line tied to the sensor that measures it. An alert on a
  WAN that went down says who to call and with which circuit ID; a site whose probe went silent lists
  every line. Shown on the site, on its hosts' Device tab and, per channel, in the alerts.
- **Network maps** - each site drawn as a tree from what Argus already knows: the internet at the top,
  then the gateway, the switches and what hangs off each, every link labelled with its port, its
  traffic both ways and how full it is (amber past 70% of the port speed, red past 90%, dashed red
  with no link), and thicker the more it carries. Click a device for its page, a link for its traffic
  chart; drag devices to arrange them (everyone sees the same map). On a phone the same tree reads as
  a list. A site's map is off until an admin turns it on, so an unused one costs nothing.
- **Diagnostics** - a ping, a traceroute or a DNS lookup from the core or any probe, from a host's
  or a probe's ⋮ menu: the results laid out for you (loss and round trips, the path hop by hop, the
  DNS server's answers beside what the checks' own resolver sees), the raw output one click away.
- **Actions** - fixes run from a sensor in trouble: restart its service or container, run a fixed
  command, save a NetScaler's config, call a webhook. Zabbix runs them on the probe that monitors the
  host (or on the core) with the host's own login; the dialog says what will run and how it went,
  with the sudoers line to paste when the host refused. Admins define them, admins and helpdesk run
  them, every run is logged.
- **Renamed sensors keep their history** - when a device renames a service, a disk or a port, Argus
  spots the old and new sensor and asks before Zabbix deletes the old one; linked, the new sensor's
  charts, uptime, incidents and reports carry on across both names.
- **Inventory** - every device with its model, firmware or OS, serial, IP and MAC, grouped by class,
  filterable by probe and group, exportable as CSV; a UniFi device with newer firmware on offer from its
  controller, or any device behind the newest on exactly its model, is flagged.
- **Tags** - coloured labels across sites ("critical", "customer-a", "poe"), on a host or on a probe
  (then on every host it monitors). Filter the tree by them and limit an alert channel to the hosts
  with a tag, so "critical" can go to a phone while the rest goes to the team channel.
- **Bulk actions** - select hosts in the tree (a group's box selects all its hosts) to acknowledge,
  pause, hide, put in maintenance, move to another group or probe, tag, or set thresholds on all of
  them at once; select problems in the Overview to acknowledge, note, pause or hide them together. Each
  host or sensor that can't be done says why, and the rest go through. **Export CSV** on the tree, the
  problem lists, History and Changes.
- **Delete a host** - from its menu or a selection (admins): Zabbix deletes it with its sensors and their
  history, Argus forgets its settings and keeps its incidents, alerts and change log entries; its open
  alerts close without a RESOLVED.
- **Change log** - who changed what and when: host settings, alert states, thresholds, groups,
  maintenance, channels, users and sign-in security, updates, settings, with each value before and
  after and an optional reason. An admin **Changes** page (searchable, by kind, probe, group and
  period, exportable as CSV) and each host's own changes; kept for a year by default.
- **Status pages** - read-only wall-screen dashboards opened with a secret link (no login),
  limited to chosen sites, optionally to your networks and an expiry; the link can be rotated. Pin a
  note on a page ("the ISP has a ticket open") for whoever is looking, and it shows the maintenance
  windows of its hosts, in progress and coming up.
- **Per-site visibility** - a helpdesk or viewer account can be limited to some sites: they see,
  act on and are alerted about only those sites' hosts, enforced on the server.
- **Auth** - three roles (admin / helpdesk / viewer), argon2id passwords, TOTP two-factor
  with recovery codes, WebAuthn passkeys, self-service password reset, admin user management,
  login rate-limiting.
- **API tokens** - personal tokens for scripts and other tools (`Authorization: Bearer ...`): a
  token acts as you with your role and sites, narrowed to read only, acknowledge and notes,
  maintenance windows, or everything; it expires, shows where it was last used, and every change it
  makes is in the change log under its name.
- **Admin Settings** - an in-app page to change the Zabbix connection, public URL, timezone,
  and login limits at runtime (no redeploy); env vars, when set, take precedence and lock the field.
- **Security** - AES-256-GCM encryption at rest for stored secrets, brute-force protection
  by IP + account.
- **Mobile-responsive** - off-canvas drawer sidebar, scrollable status chips, stacked card
  layout with labeled fields on small screens.
- **Live probes + enrollment** - real Zabbix proxy status, plus one-click **token enrollment**:
  create a token in the GUI, run the generated `docker run` for the self-enrolling `argus-probe`
  image, and the probe signs its own cert and registers itself (private key never leaves the probe).

Argus is not tied to a specific network vendor or topology. Any setup that runs Zabbix -
from a homelab to a multi-site enterprise - can layer Argus on top.

## Repository layout

| Path | What |
|---|---|
| [`argus/`](argus/README.md) | The app - Go backend + React frontend, packaged as a Docker image to GHCR |
| [`deploy/`](deploy/README.md) | Deploy kit - the self-installing **core appliance VM** (`core-vm/`), Zabbix core install scripts, PKI, unRAID templates, checklist |
| [`docs/DESIGN.md`](docs/DESIGN.md) | Full design document (architecture, device classes, thresholds, roadmap) |
| [`docs/hosts/`](docs/hosts/README.md) | Per-device monitoring guides - one per class (Linux/Windows SNMP, UniFi, AdGuard/DNS, Home Assistant, UPS, unRAID + Ugreen), with setup and credentials |
| [`docs/discovery.md`](docs/discovery.md) | Network discovery - subnet scans + UniFi controller sweeps, review the candidates, adopt devices |
| [`docs/thresholds.md`](docs/thresholds.md) | Thresholds - fleet-wide alert defaults, per-device overrides, and sensor-category order |
| [`ROADMAP.md`](ROADMAP.md) | Tracking checklist of what's built and what's left |
| [`.github/workflows/`](.github/workflows/build.yml) | CI - builds the Argus image, pushes to `ghcr.io/<owner>/argus`, auto-publishes GitHub Releases on tags |
| [`CHANGELOG.md`](CHANGELOG.md) | Release-by-release history |

### Related repositories

Argus is split across three repos (image names stay the same regardless):

| Repo | What | Image |
|---|---|---|
| **argus-core** (this repo) | The app + docs + deploy kit | `ghcr.io/<owner>/argus` |
| [**argus-probe**](https://github.com/g-guglielmi/argus-probe) | The monitoring probe - self-enrolling Docker image + self-configuring golden VM | `ghcr.io/<owner>/argus-probe` |
| [**argus-updater**](https://github.com/g-guglielmi/argus-updater) | The core self-update sidecar | `ghcr.io/<owner>/argus-updater` |

---

## Installation - two paths

**Option A - the appliance VM (recommended for new deployments).** One self-installing golden
image with the whole core baked in: Zabbix 7.0 (server + frontend), PostgreSQL + TimescaleDB,
the probe-enrollment PKI, and Argus + its update sidecar.

1. Download `argus-core-vm.ova` / `.qcow2` / `.vhd.gz`: the first line of
   [the latest release](https://github.com/g-guglielmi/argus-core/releases/latest) links the current
   image (a `core-vm/vX.Y.Z` release of its own).
2. Import it (2+ vCPU, 4+ GB RAM, more for bigger fleets: Zabbix is sized to the VM at every boot;
   the 100 GB disk is thin) and boot it on a DHCP network.
3. Browse to `http://<vm-ip>/` and fill in **one form** (hostname, keyboard, timezone, your
   admin email + password). A live progress page configures everything - database, Zabbix,
   accounts and API token, certificates, Argus - in a few minutes, ending at your sign-in.
4. The VM's console (or an SSH login of its Debian user) opens a menu: address and DNS, hostname,
   service restarts, logs, OS updates, growing the disk, reboot, and a shell when you need one.

No Zabbix frontend wizard, no token copy-pasting, no SQL. Details, the security model, and
what each step does: [`deploy/core-vm/README.md`](deploy/core-vm/README.md).

**Option B - manual install.** For anything the appliance doesn't fit: a distro of your
choice, an existing Zabbix, or Argus on a **separate VM** from the Zabbix core (it only needs
to reach the API). The full guide below walks through the same stack the appliance ships -
if you already have Zabbix, skip to [Deploy Argus](#2-deploy-argus).

Both keep each container's files in **`/docker/<container name>`** (`/docker/argus`, its CA in
`/docker/argus/pki`, `/docker/argus-update`, `/docker/argus-probe` on a probe VM):
[docs/folder-layout.md](docs/folder-layout.md).

---

## Option B - manual deployment guide

### Prerequisites

| Component | Where | Notes |
|---|---|---|
| **Core VM** | A Linux VM (Debian 12+ / Ubuntu 24.04+) | Runs Zabbix server + PostgreSQL/TimescaleDB + Argus |
| **Docker Engine** | On the core VM | For the Argus container (and optionally probes) |
| **Probes** (optional) | One per remote site | Zabbix active proxy in a container (unRAID, Docker VM, etc.) |
| **Reverse proxy** (optional) | HAProxy / nginx / Caddy | For HTTPS + custom FQDN; not required for LAN-only use |

### 1. Deploy the Zabbix core

> The [`deploy/`](deploy/README.md) directory contains automated scripts and a
> [step-by-step checklist](deploy/PHASE0-CHECKLIST.md). Below is the condensed version.

#### 1a. Generate the PKI (mutual TLS for probes)

```bash
cd deploy/pki && chmod +x gen-certs.sh && ./gen-certs.sh
```

This creates a private CA and per-site client certificates in `pki/out/`. To add a site
later: `./gen-certs.sh mynewsite` (reuses the existing CA).

**Key rule:** `ca.key` stays offline. Each probe gets only `ca.crt` + its own cert + key.

#### 1b. Install Zabbix + PostgreSQL + TimescaleDB

```bash
cd deploy/core && chmod +x setup-core.sh
sudo DBPASS='<choose-a-strong-password>' ./setup-core.sh
```

The script installs Zabbix 7.0 LTS, PostgreSQL, and TimescaleDB (pinned to a
line that Zabbix supports, its usage reporting turned off). Then append the TLS + tuning config and deploy the certs:

```bash
cat zabbix_server.conf.snippet | sudo tee -a /etc/zabbix/zabbix_server.conf
sudo argus-size-zabbix --apply --tune   # caches, process counts and PostgreSQL for this machine; every boot re-runs it

sudo mkdir -p /etc/zabbix/certs
sudo cp ../pki/out/{ca.crt,zabbix-core.crt,zabbix-core.key} /etc/zabbix/certs/
sudo chown -R zabbix:zabbix /etc/zabbix/certs
sudo chmod 600 /etc/zabbix/certs/zabbix-core.key
```

Start the services:

```bash
sudo systemctl enable --now zabbix-server zabbix-agent2 nginx php8.4-fpm
```

Two steps are manual:
1. **Nginx** - uncomment `listen` / `server_name` in `/etc/zabbix/nginx.conf`, then
   restart nginx + php-fpm.
2. **Frontend wizard** - open `http://<core-ip>:8080` in a browser and complete the
   setup (DB connection, admin password, timezone). Set **Housekeeping** retention:
   history 30d, trends 730d, compression after 7d. (Once Argus is running you can also set
   these later in Argus under **Settings → Data retention**, if its Zabbix token is a Super admin.)

> **The Zabbix UI over https (:8443).** Once Argus runs on this VM with its update sidecar (sections
> 2 and 3), its host tools make the core match the appliance: the Zabbix frontend and API are also
> served over https on **:8443**, with a certificate for the VM signed by the monitoring CA in
> `/docker/argus/pki`, and the plain `:8080` then answers only the VM and its containers
> (`argus-web-guard`, DESIGN 14c). From then on open the Zabbix UI on `https://<core-ip>:8443`
> (install `ca.crt` on your PC to trust it); anything else that reaches `:8080` from another machine
> moves to `:8443`, or `sudo touch /etc/argus-core/zabbix-http-open` keeps `:8080` open.
> **Zabbix on its own VM** (Argus elsewhere) gets none of this, since Argus's host tools run only
> where Argus does: put its frontend behind https on `:8443` yourself, so the API token never
> crosses the LAN in clear ([deploy/README.md](deploy/README.md#the-zabbix-frontend-over-https-8443)
> has the certificate and the nginx server).

#### 1c. Register a probe (per remote site)

In the Zabbix UI → **Administration → Proxies → Create proxy**:
- Name: `proxy-<site>` (must match the probe's `ZBX_HOSTNAME`)
- Mode: **Active**
- Encryption → Connections from proxy: **Certificate**;
  Issuer `CN=Monitoring Core CA`, Subject `CN=proxy-<site>`

#### 1d. Deploy the probe container

Copy `ca.crt` + `proxy-<site>.crt` + `proxy-<site>.key` to the probe host, then run:

```bash
deploy/probe/run-probe.sh <site> <core-ip> [appdata-dir]
```

Or import the **unRAID template** (`deploy/unraid/zabbix-proxy-site1.xml`) via the Docker
tab → Add Container → Template dropdown.

The probe dials out to the core on TCP 10051 - no inbound ports needed at the remote site.
It buffers up to 7 days of data if the core is unreachable.

#### 1e. Verify

- Zabbix UI → Proxies → the proxy shows **Last seen** ticking (green).
- Add a test host (e.g. a gateway, ICMP Ping template, monitored by the proxy).
- Monitoring → Latest data should show ping values within 1-2 minutes.

### 2. Deploy Argus

> Full env-var reference: [`argus/README.md`](argus/README.md#configuration-env-vars)
>
> unRAID template: [`deploy/unraid/argus.xml`](deploy/unraid/argus.xml)
>
> Per-device monitoring guides, one per class (SNMP, UniFi, AdGuard/DNS, Home Assistant, UPS, unRAID +
> Ugreen), with setup and credentials: [`docs/hosts/`](docs/hosts/README.md)

#### 2a. Create a Zabbix API token

In the Zabbix UI → **Users → API tokens → Create API token**. The token needs **write**
scope (for acknowledge and pause). Copy the token value.

#### 2b. Run the container

```bash
docker run -d \
  --name argus \
  --restart unless-stopped \
  -p 8081:8080 \
  -v /docker/argus:/data \
  -v /docker/argus/pki:/data/pki:ro \
  -v /docker/argus/pki:/ca:ro \
  -v /docker/argus-update:/update \
  -e ARGUS_UPDATE_DIR=/update \
  -e ARGUS_CA_CERT_FILE=/ca/ca.crt \
  -e ARGUS_CA_KEY_FILE=/ca/ca.key \
  -e ARGUS_ZABBIX_API_URL=https://10.0.0.10:8443/api_jsonrpc.php \
  -e ARGUS_ZABBIX_API_TOKEN=<zabbix-api-token> \
  -e ARGUS_ADMIN_EMAIL=admin@example.com \
  -e ARGUS_ADMIN_PASSWORD=<strong-password> \
  -e ARGUS_COOKIE_SECURE=true \
  -e ARGUS_PUBLIC_URL=https://monitoring.example.com \
  -e ARGUS_TZ=Europe/Rome \
  -e ARGUS_SECRET_KEY=<run: openssl rand -hex 32 - set once, keep stable> \
  -e ARGUS_TRUST_PROXY=true \
  -e ARGUS_RP_ID=monitoring.example.com \
  -e ARGUS_RP_DISPLAY_NAME=Argus \
  -e ARGUS_RP_ORIGINS=https://monitoring.example.com \
  ghcr.io/<your-account>/argus:latest
```

> **First run:** `ARGUS_ADMIN_EMAIL` / `ARGUS_ADMIN_PASSWORD` seed the initial admin only
> when the database is empty; they're ignored afterwards, so you can drop them on later runs.
>
> **Folders** ([docs/folder-layout.md](docs/folder-layout.md)): `/docker/argus` holds the database;
> put the CA (`ca.crt` + `ca.key`, which the **Add probe** wizard signs probe certificates with) in
> `/docker/argus/pki`, owned by root and readable by the container's group
> (`sudo chown -R root:65532 /docker/argus/pki && sudo chmod 750 /docker/argus/pki && sudo chmod 440 /docker/argus/pki/ca.key`);
> `/docker/argus-update` is the channel shared with the update sidecar (section 3).
>
> **Port note:** the Zabbix web UI usually holds host 8080, so Argus is published on host
> 8081 (→ container 8080).
>
> **Zabbix API over https:** the token is a super-admin credential sent as a `Bearer` header on
> every poll, so use the https address, `https://<core>:8443/api_jsonrpc.php`, whenever Argus and
> Zabbix are on different machines. The core appliance serves it, so does a core installed by hand
> once Argus runs on it (section 1b), and for a Zabbix on its own VM
> [deploy/README.md](deploy/README.md#the-zabbix-frontend-over-https-8443) shows the nginx server
> to add. The certificate is signed by the monitoring CA, and Argus trusts that CA through the
> `ca.crt` it already mounts (`ARGUS_CA_CERT_FILE`; another CA goes in `ARGUS_ZABBIX_CA_FILE`).
> Over plain http to another host, Argus logs a warning at start. An Argus on the same VM as Zabbix
> may also use `http://<core-ip>:8080/api_jsonrpc.php`: its requests never leave the machine, and
> the plain `:8080` keeps answering the VM and its containers after the LAN moves to `:8443`
> (`argus-web-guard`, DESIGN 14c).
>
> **Passkeys** (`ARGUS_RP_*`) need HTTPS + a real domain - omit them for a plain-HTTP/IP
> setup and Argus falls back to password + TOTP.
>
> **`ARGUS_SECRET_KEY`** encrypts stored secrets at rest; keep it off the data volume and
> **stable** - changing it makes existing encrypted values unreadable. Use at least 20 characters
> (`openssl rand -hex 32`): a new install refuses a shorter one, an existing one warns at start.
>
> **`ARGUS_TRUST_PROXY`** is required behind a reverse proxy for correct client addresses:
> `true` for one proxy on the LAN or the same host, or the proxies' addresses / networks
> (`10.0.0.2,10.0.5.0/24`) for a chain like NetScaler in front of HAProxy (ensure the proxy sends
> `X-Forwarded-For`). Leave it empty when people reach Argus directly. Also editable in
> **Settings -> Reverse proxy**. With an https Public URL, session cookies are `Secure` by default.

#### 2c. Verify

Open Argus at the https address of your reverse proxy (the Public URL above) - you should see the
login page. Sign in with the admin credentials from step 2b. The Monitoring tab should show hosts
and live data from Zabbix. For a LAN-only trial over plain http, leave out `ARGUS_COOKIE_SECURE`
and the https Public URL and open `http://<core-ip>:8081`: a `Secure` cookie is never sent over
http, so the two settings together with a plain-http address can't sign in.

### 3. Updating Argus

Releases carry `:latest` and `:vX.Y.Z`; the tip of `main` is `:testing` and is not meant for
production. Argus checks for a newer release on its own and offers it on the **Updates** page (the
sidecar applies it); by hand, it is a pull and a recreate:

```bash
docker pull ghcr.io/<your-account>/argus:latest
docker rm -f argus
docker run -d --name argus ... # same run command as above
```

State (SQLite database + encryption keyfile) lives on the `/data` volume and persists
across container recreations.

---

## Configuration reference

All Argus configuration is via environment variables. Full table with defaults:
[`argus/README.md` - Configuration (env vars)](argus/README.md#configuration-env-vars). Several
(Zabbix URL + token, Public URL, timezone, login limits) can also be changed at runtime from the
admin **Settings** page - a set env var takes precedence and locks the field.

| Group | Vars |
|---|---|
| **Core** | `ARGUS_ZABBIX_API_URL`, `ARGUS_ZABBIX_API_TOKEN`, `ARGUS_DATA_DIR`, `ARGUS_LISTEN` |
| **First-run admin** | `ARGUS_ADMIN_EMAIL`, `ARGUS_ADMIN_PASSWORD` |
| **Security** | `ARGUS_COOKIE_SECURE`, `ARGUS_SECRET_KEY`, `ARGUS_TRUST_PROXY`, `ARGUS_LOGIN_MAX_ATTEMPTS`, `ARGUS_LOGIN_WINDOW_MINUTES` |
| **Notifications** | `ARGUS_PUBLIC_URL`, `ARGUS_TZ`, `ARGUS_ALERT_DELAY_SECONDS`, `ARGUS_SETTLE_SECONDS`, `ARGUS_HEARTBEAT_URL` |
| **Change log** | `ARGUS_CHANGES_KEEP_DAYS`, `ARGUS_SYSLOG_SERVER`, `ARGUS_SYSLOG_PROTOCOL`, `ARGUS_SYSLOG_FACILITY` |
| **Microsoft 365 service health** | `ARGUS_M365_TENANT_ID`, `ARGUS_M365_CLIENT_ID`, `ARGUS_M365_CLIENT_SECRET` |
| **Probes** | `ARGUS_CA_CERT_FILE`, `ARGUS_CA_KEY_FILE`, `ARGUS_PROBE_CORE_HOST`, `ARGUS_PROBE_KIT_CORE_HOST`, `ARGUS_PROBE_KIT_HOSTS_DAYS`, `ARGUS_PROBE_AUTOSCALE` |
| **Passkeys** | `ARGUS_RP_ID`, `ARGUS_RP_DISPLAY_NAME`, `ARGUS_RP_ORIGINS` |

---

## Architecture

```
Remote sites
  └─ PROBE  [Docker container per site]
        └─ Zabbix active proxy + SQLite spool (7-day offline buffer)
           │
           │  pushes (probe INITIATES) ─── mutual TLS ──▶ core :10051
           ▼
CORE  [VM]
  ├─ zabbix-server                 collection engine, triggers, thresholds
  ├─ zabbix-web                    JSON-RPC API (admin "engine room")
  ├─ PostgreSQL + TimescaleDB      history + trends (time-series store)
  └─ ARGUS  [Docker container]     UI + auth + notifications
        ▲
     reverse proxy (optional)      HTTPS + custom FQDN
```

- **Probes** are Zabbix active proxies - they dial out to the core, so remote sites need
  only **outbound** TCP 10051. No inbound ports required.
- **Mutual TLS**: one shared CA, one unique client cert per site. A compromised probe key
  is contained to that site.
- **Argus** reads from the Zabbix API (JSON-RPC) and stores its own state (users, channels,
  suppressions) in an embedded SQLite database on a mounted volume.

---

## CI/CD

GitHub Actions (`.github/workflows/build.yml`):
- **Push to `main`** → a dependency gate (`govulncheck` at the toolchain the image builds with,
  `npm audit` on the production dependencies, the collector tests), then the app image (`argus`)
  → pushed as `:testing` + `:sha-xxxxx` to GHCR. The probe image is built in its own repository
  (`argus-probe`).
- **Push a tag `vX.Y.Z`** → the versioned image, pushed as `:vX.Y.Z` + `:latest` (and `:testing`)
  → a GitHub Release published from the matching `CHANGELOG.md` section.
- **Every image is signed** (Sigstore, keyless) by the workflow itself, and the base images are
  pinned by digest (Dependabot keeps them moving). To check that an image came from this build and
  not from someone holding a registry token:
  ```bash
  cosign verify --certificate-oidc-issuer https://token.actions.githubusercontent.com --certificate-identity-regexp '^https://github.com/g-guglielmi/argus-core/.github/workflows/build.yml@' ghcr.io/g-guglielmi/argus:latest
  ```
- **Every Monday** (`.github/workflows/scan.yml`, also on demand) → the dependency gate again, Trivy
  over the three published images (core, probe, updater) for known vulnerabilities in what they
  carry, and Trivy over the three repositories for misconfigurations and committed secrets. A failed
  run is the alert. CodeQL (default setup) and Dependabot (alerts, security updates, weekly version
  bumps) watch the three repositories through GitHub's own alerts.

See [`docs/RELEASING.md`](docs/RELEASING.md) for the step-by-step release checklist (and the
concurrency gotcha that can silently cancel a tag build).

---

## Status & roadmap

**Shipped:**
- v0.1.0 - Feature-complete UI (monitoring tree, states, overview, auth, passkeys, users)
- v0.2.0-v0.2.3 - Notifications (alerting engine, channels, rich messages, trend graphs)
- v0.2.4-v0.2.6 - Mobile-responsive layout
- v0.2.7-v0.2.8 - Security hardening (rate limiting, at-rest encryption)
- v0.3.0 - Admin Settings page (runtime config)
- v0.3.1 - Deep-link URLs (view reflected in the address bar; reload/bookmark/share safe)
- v0.3.2 - Sidebar polish (persist collapsed state; theme moved to Settings/Account)
- v0.3.3 - Self-service password reset (emailed single-use link)
- v0.4.0 - Probe enrollment (GUI token → self-enrolling `argus-probe` container)
- v0.4.x - Device classes (~20 classes: SNMP, HTTP APIs, agentless collectors) + network discovery
  (scan a subnet from a probe or the core, fingerprint, review + adopt; UniFi controller sweep with
  server-side macro pre-fill - see [`docs/discovery.md`](docs/discovery.md))
- v0.5.x - Thresholds UI: fleet-wide alert defaults + per-device overrides + sensor-category order
  from the GUI (no more hand-edited macros - see [`docs/thresholds.md`](docs/thresholds.md))

**Planned:**
- Global search - top-bar quick-switcher to jump to a host/sensor by name, IP, or tag
  (server-side, for large deployments; see DESIGN §16)
- Per-channel severity filter, labeled graph axes
- Scaling pass for large deployments (~6000 sensors)

See [`docs/DESIGN.md`](docs/DESIGN.md) for the full design and device-class definitions.

## License

Argus is free software licensed under the **GNU Affero General Public License v3.0**
(see [`LICENSE`](LICENSE)). Source: <https://github.com/g-guglielmi/argus-core>

Copyright (C) 2026 g-guglielmi

This program is free software: you can redistribute it and/or modify it under the
terms of the GNU Affero General Public License as published by the Free Software
Foundation, either version 3 of the License, or (at your option) any later version.
Because it is network-served software, the AGPL's §13 applies: if you run a modified
version and let users interact with it over a network, you must also offer them the
corresponding source.

The PDF reports are set in Open Sans (Google, Apache License 2.0), bundled unmodified with its
licence in [`argus/internal/report/fonts`](argus/internal/report/fonts).
