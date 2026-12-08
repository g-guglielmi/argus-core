# Phase 0 - Deployment Kit (Foundations)

> **Fastest path:** the self-installing **core appliance VM** ([`core-vm/`](core-vm/README.md))
> does everything in this runbook - Zabbix + database + PKI + Argus - through one first-boot
> form. This kit is the **manual alternative** for a distro of your choice, an existing Zabbix,
> or a split Zabbix/Argus layout.

Goal of Phase 0: stand up the **core** (Zabbix server + web + PostgreSQL/TimescaleDB) and
**one probe** (site1) that connects to the core over **mutual TLS**, proving one device
flows end-to-end. Everything else builds on this.

> ⚠️ These scripts run on your Linux VM / unRAID, not on the machine Claude runs on.
> They are **reviewed starting points**, not tested-in-your-env artifacts. Read each one,
> adjust OS/version/paths, and we iterate as you run them.

## Architecture recap (see ../docs/DESIGN.md)

```
Probe (site)  --active mTLS-->  core:10051   (proxy INITIATES; no inbound at the site)
Core VM: zabbix-server + zabbix-web (API) + PostgreSQL+TimescaleDB
```

- **Active proxy** = the probe dials out to the core. Remote sites need only **outbound**
  to `core:10051`. The **core** is the only side that publishes an inbound port.
- **mTLS**: a small private CA signs one server cert (core) and one client cert per probe.

## Runbook (do in this order)

### 1. Generate the PKI  → `pki/gen-certs.sh`
Run once, anywhere with `openssl` (ideally on the core VM). Produces:
- `ca.crt` / `ca.key` - your monitoring CA (keep `ca.key` safe/offline).
- `zabbix-core.crt` / `.key` - server cert for the core.
- `proxy-<site>.crt` / `.key` - one client cert per site (site1, site2, site3, site4, site5).

Copy `ca.crt` + `zabbix-core.*` to the core; copy `ca.crt` + `proxy-<site>.*` to each probe.
**Never copy `ca.key` or other sites' keys to a probe.**

The CA lasts ten years. On a core where Argus and its host tools run, it renews itself two years
before its end (`argus-cert-renew`, DESIGN 14c). Elsewhere (Argus on its own machine, a CA kept
offline) Argus warns a year ahead: `RENEW_CA=1 ./gen-certs.sh` signs `ca.crt` again with `ca.key`, the
same name and key, so every certificate it signed stays trusted. Put the new `ca.crt` where the old one
is: Argus's `/ca` mount (it reads it within five minutes and hands it to the probes at their
check-in), Zabbix's `TLSCAFile` (then restart zabbix-server), and the PCs that trust it.

### 2. Stand up the core  → `core/setup-core.sh`
Debian 12 / Ubuntu 24.04 assumed (apt). Installs Zabbix 7.0 LTS, PostgreSQL 16 +
TimescaleDB, creates the DB, imports schema, enables Timescale compression/partitioning.
Then apply the TLS + tuning snippet: `core/zabbix_server.conf.snippet`.

It also sets up **OS patching** (DESIGN §14c): `unattended-upgrades` (security updates, and Debian's point
releases when they come out - it respects the TimescaleDB hold) + `needrestart`, with the core's **reboot left to you** (Argus schedules it
on the **Updates** page, in the Argus core section; default is notify-only). A host reporter writes the core's patch status
into `ARGUS_STATE_DIR` (default `/docker/argus-update`, see [docs/folder-layout.md](../docs/folder-layout.md)) - set that to the **same host path** you map as the
Argus container's `ARGUS_UPDATE_DIR`, so the core shows its own status and the chosen reboot window is
honoured locally. Probe VMs patch themselves and reboot in their reboot window (Updates > Probes: every
day at 03:00 by default, on the core's clock), and report status the same way.

The same channel handles **core Zabbix minor updates**: the reporter includes the installed +
candidate `zabbix-*` version, the Updates page shows "core vs fleet" and offers a second
weekly window (notify-only by default) in which a host timer applies same-major `zabbix-*` updates
and restarts `zabbix-server` (a seconds-long blip the proxies buffer through). Major Zabbix
upgrades are never automated. It also carries **core time**: the VM's timezone and NTP sync
state, with a warning in Settings when the clock is not synchronized. The timezone follows the
existing **Settings → General → Timezone** setting (`ARGUS_TZ`) - one value drives the app's
timestamps AND the VM's clock (a host timer applies changes via `timedatectl` after validating
against zoneinfo; the built-in UTC default is never pushed).

> On an **already-running core** that predates this, don't re-run the whole installer - run the
> standalone `core/setup-core-patching.sh` once: `sudo ARGUS_STATE_DIR=/docker/argus-update ./setup-core-patching.sh`
> (the host path bound to the core container's `/update`). It installs the patching policy and the
> host scripts and units from `core/host`; from then on the argus-updater keeps those current after
> each core update, so it never needs re-running (DESIGN 14c). The same host tools carry the
> console menu: `sudo argus-console` for networking, hostname, restarts, logs, OS updates and the
> rest (DESIGN 14f); on the appliance it is the Debian user's login shell.

After it's up:
- Zabbix web UI (admin engine room) on the VM - lock it to the private network / admin only. With
  Argus on the same VM, its host tools add https on `:8443` and keep `:8080` for the VM itself (next).

#### The Zabbix frontend over https (:8443)

The Zabbix API token Argus uses is a super-admin credential, so the frontend should be reached over
https from any other machine. **Argus on the same VM:** nothing to do. Once Argus and its update
sidecar run there, `argus-web-guard` (a host tool, DESIGN 14c) serves the frontend and API on
`:8443` with a certificate for the VM signed by the CA in `/docker/argus/pki`, and narrows the plain
`:8080` to the VM and its containers. `journalctl -t argus-web-guard` says what it did, and
`/etc/argus-core/zabbix-http-open` keeps `:8080` open to the LAN. That certificate and the Zabbix
server's (`zabbix-core.crt`, two years from `gen-certs.sh`, the one every probe checks) renew
themselves 30 days before their end, signed again by the CA with the same names (`argus-cert-renew`,
DESIGN 14c), as long as the CA stays in `/docker/argus/pki`.

**Zabbix on its own VM** (Argus elsewhere): Argus's host tools never run there, so add the same
https server yourself. On the Zabbix VM, with `ca.crt` + `ca.key` from `pki/out` copied next to you
(take `ca.key` away again afterwards), and your VM's name and address in place of the examples:

```bash
sudo install -d -m 700 /etc/nginx/argus
sudo openssl req -newkey rsa:2048 -nodes -subj "/CN=zabbix.example.lan" \
  -keyout /etc/nginx/argus/argus-web.key -out /tmp/argus-web.csr
printf 'subjectAltName=DNS:zabbix.example.lan,IP:10.0.0.10\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' > /tmp/argus-web.ext
sudo openssl x509 -req -in /tmp/argus-web.csr -CA ca.crt -CAkey ca.key -set_serial "0x$(openssl rand -hex 16)" \
  -days 730 -sha256 -extfile /tmp/argus-web.ext -out /etc/nginx/argus/argus-web.crt
```

Then `/etc/nginx/conf.d/argus-zabbix-https.conf` (the port in `proxy_pass` is the `listen` of
`/etc/zabbix/nginx.conf`), and `sudo nginx -t && sudo systemctl reload nginx`:

```nginx
server {
    listen 8443 ssl;
    server_name _;
    ssl_certificate /etc/nginx/argus/argus-web.crt;
    ssl_certificate_key /etc/nginx/argus/argus-web.key;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_prefer_server_ciphers off;
    client_max_body_size 16m;
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto https;
        proxy_read_timeout 300s;
    }
}
```

Point Argus at `https://<zabbix-vm>:8443/api_jsonrpc.php`; it trusts the certificate through the
`ca.crt` it mounts. Then close `:8080` to everything but the VM itself at your firewall, or bind the
zabbix vhost to `listen 127.0.0.1:8080;`. Nothing renews these certificates on a VM without Argus:
sign them again the same way before they end (`argus-web.crt` after two years, and `zabbix-core.crt`,
which every probe checks; `openssl x509 -in <crt> -noout -enddate` shows when).

- Publish **TCP 10051** to wherever probes will reach it (LAN via Site Magic today; a NAT/
  HAProxy TCP-passthrough rule for future no-VPN sites).

### 3. Register the site1 proxy in Zabbix
In the Zabbix web UI → **Data collection → Proxies → Create proxy**:
- Proxy name: `proxy-site1` (must match the probe's `ZBX_HOSTNAME`).
- Mode: **Active**.
- Encryption → **Connections from proxy: Certificate**; Issuer `CN=Monitoring Core CA`,
  Subject `CN=proxy-site1` (pins this exact probe).

### 4. Deploy the site1 probe  → `probe/run-probe.sh` (or unRAID XML)
- On the unRAID box: import `unraid/zabbix-proxy-site1.xml` via Community Applications
  → **Add Container**, fill in the core host + cert paths.
- Elsewhere (the Docker VM sites): `probe/run-probe.sh site1 core.example.lan`.

### 5. Prove the pipeline
Add one test host in Zabbix (e.g. the UniFi gateway IP) assigned to `proxy-site1`
with a single ICMP ping item. Confirm data arrives through the proxy. Then pull the
core's network briefly and confirm the proxy buffers + flushes on reconnect.

## Monitoring specific hosts (temperatures, agents, services)

Per-host setup guides moved to [`../docs/hosts/`](../docs/hosts/README.md):

- **unRAID** disk + CPU temperatures (SNMP + System Temperature plugins, extend scripts):
  [`docs/hosts/unraid.md`](../docs/hosts/unraid.md)
- **Ugreen NAS** (Zabbix agent 2 container on UGOS, no-wake SMART temps):
  [`docs/hosts/ugreen.md`](../docs/hosts/ugreen.md)
- **Windows** SNMP + opt-in service monitoring: [`docs/hosts/windows.md`](../docs/hosts/windows.md)

## Official docs vs. this script

They do the **same base steps** - the Zabbix installer page (repo → packages → DB → schema)
is now confirmed exact for Debian 13 / Zabbix 7.0. `setup-core.sh` automates those *and* adds
three things the basic doc flow does **not** cover: **TimescaleDB**, the **TLS config** for
proxies, and **retention** tuning. It also checks the Zabbix and TimescaleDB repository signing keys
against their published fingerprints before apt trusts them.

Recommended: run `setup-core.sh` for the whole thing, but keep the official page open as the
reference. Two steps stay **manual either way** (neither the docs nor the script can finish them
headless):
- **Nginx**: uncomment `listen`/`server_name` in `/etc/zabbix/nginx.conf`, then restart nginx + php-fpm.
- **Frontend setup wizard** in the browser (DB connection, admin password, timezone).

If you'd rather follow the docs by hand for the base install, do that, then apply only the
TimescaleDB block from `setup-core.sh` + the `zabbix_server.conf.snippet`. Same result.

## Adding a new remote site - token enrollment from the Argus GUI (preferred)

Once Argus is running with the CA mounted (`ARGUS_CA_CERT_FILE` / `ARGUS_CA_KEY_FILE`), adding a
probe no longer needs `gen-certs.sh` or manual proxy registration:

**Prerequisites (one-time):**
- Mount the CA (`ca.crt` + `ca.key`) read-only into the Argus container and set the two
  `ARGUS_CA_*` paths; set the **probe core host** (the address probes dial for `:10051`) - either
  via `ARGUS_PROBE_CORE_HOST` or in **Settings → Probes** (no redeploy). **Prefer an IP
  here, not an FQDN:** the Zabbix proxy re-resolves this address on every data send (very frequent),
  so a name generates heavy DNS load - an IP eliminates it. Changing this value re-points the
  **whole fleet**: each probe picks up the new host from its check-in and applies it at its next
  restart (no re-enrollment). A probe can still override the central value with `-e ZBX_SERVER_HOST=…`
  on its `docker run` (pins one probe, and that pin wins over the central re-sync).
- Set the **Public URL** to the core's **public FQDN** from the start: it is the address every
  probe checks in at, taken at enrollment and kept, so a probe enrolled with it checks in from any
  network. A **field kit** (a probe you bring to a network for a while, turned into one from its ⋮
  menu on the Probes page) dials Zabbix at the **Field kit core host** instead of the probe core
  host (`ARGUS_PROBE_KIT_CORE_HOST` or **Settings → Probes**): the core's public address, with
  `:10051` reachable from outside. Empty, field kits use the probe core host. A kit away doesn't
  alert: going quiet for 15 minutes is told once as a system notice, with an all-clear when it is
  back. It alerts as any probe when it doesn't come back from a reboot (its reboot window with a
  reboot pending, or a Reboot now), or when it still checks in but its probe sends nothing; after **Field kit hosts kept for** days away (`ARGUS_PROBE_KIT_HOSTS_DAYS`, default 14,
  `0` keeps them) the hosts it monitors are removed, history kept, and its Field kit popup removes
  them at once before you take it to the next network.
- The Zabbix API token Argus uses must have **super-admin** rights (to run `proxy.create`, and
  `script.create` for the actions).
- **Actions** (DESIGN 7r) run where a host is monitored: probes allow them from probe/v7.0.32-r24
  (`-e ZBX_ENABLEREMOTECOMMANDS=0` on a probe turns them off there), the core's Zabbix server once
  `argus-size-zabbix` has written `EnableGlobalScripts=1` into its block (the host tools do it after
  an update and restart the Zabbix server once).
- For remote sites with no VPN, publish **TCP 10051** on the core to the internet (HAProxy TCP
  passthrough / NAT), and make the `ghcr.io/<owner>/argus-probe` package public (or `docker login`).

**Per probe:**
1. In Argus → **Probes → Add probe**: enter the site name + token TTL. Argus mints a single-use
   token and shows a ready-to-deploy **`docker run`** *or* **unRAID XML template** for
   `argus-probe`, with the enroll URL + token filled in (the token is shown once).
2. On the site's Docker host, run that command (or import the XML on unRAID). On first boot the probe generates its own key +
   CSR, redeems the token (`/api/enroll`), receives its signed cert + `ca.crt`, and starts the
   proxy. **The private key never leaves the probe.** Certs persist on the mounted volume, so the
   single-use token isn't re-redeemed on restart.
3. The proxy appears **online** in the Probes list within a minute.

**A probe on its own box: DietPi (Raspberry Pi or mini PC).** The **DietPi (Raspberry Pi or mini
PC)** method in Add probe puts the probe on a 64-bit Raspberry Pi (3, 4, 5 or Zero 2 W), a NanoPi
NEO3, or an x86-64 mini PC with UEFI, on a network cable. Like a probe VM it reports and
applies its security updates and reboots only in its reboot window (DESIGN 14a, 14c). The NanoPi
NEO3 Plus waits for DietPi's own image: the wizard offers it by itself the day DietPi publishes
one (DietPi's Zero2 image no longer starts it). With **Field kit** on (the default for a board on an SD card) the token makes it a field kit from its first boot, so it dials the Field kit core host and
needs the Public URL and `:10051` reachable from the networks it goes to.

The kit is two files:
- **The dietpi.txt lines**: `AUTO_SETUP_AUTOMATED=1`, a generated `AUTO_SETUP_GLOBAL_PASSWORD` (the
  root and dietpi password, generated by Argus when the token is minted and kept encrypted: once the
  probe has enrolled, its Console button on the Probes page shows it; DietPi takes it out of the
  file at first boot), `AUTO_SETUP_NET_HOSTNAME` (the proxy name),
  `AUTO_SETUP_TIMEZONE` (Argus's), `AUTO_SETUP_KEYBOARD_LAYOUT`, `AUTO_SETUP_INSTALL_SOFTWARE_ID=docker`,
  `AUTO_SETUP_CUSTOM_SCRIPT_EXEC=0`, `SURVEY_OPTED_IN=0` and `CONFIG_CHECK_APT_UPDATES=1` (DietPi only
  checks; the patching below applies).
- **`Automation_Custom_Script.sh`**, run once by DietPi as root after its first-run installs: it
  starts the probe and its argus-updater sidecar under `/docker/argus-<proxy>` (like the Docker run
  method); sets up the probe VM's patching (`unattended-upgrades` for the security suite, plus
  everything from `archive.raspberrypi.com` on a Pi and from DietPi's own `dietpi.com/apt` where it
  is set up: a NanoPi's kernel and bootloader, `needrestart`, apt's daily timers that DietPi
  masks turned back on, no automatic reboot); installs the host tools from the probe image, as the
  sidecar keeps doing after each update; then takes the spent token out of its copies. A failed
  start keeps the token, so a rerun can still enroll.

**On a Raspberry Pi or a NanoPi:**
1. Flash DietPi (the Trixie image the wizard links) on an SD card.
2. Reopen the card: `dietpi.txt` is on its FAT boot partition (a Pi) or its small `DIETPISETUP`
   partition (a NanoPi). If Windows shows no new drive after the flash, give that partition a
   letter in Disk Management (some flashing tools leave it without one). Pick it in the wizard:
   Argus sets the lines in the browser (the file never leaves it) and hands it back to save over the
   original.
   DietPi reads its own lines from that file, so it is edited, never replaced. The wizard also shows
   the lines to set by hand.
3. Save the wizard's `Automation_Custom_Script.sh` next to it.
4. Boot the Pi on a cable. The first boot updates DietPi and installs Docker (10 to 15 minutes),
   then the probe enrolls. Wi-Fi isn't set up by the wizard: for it, set `aWIFI_SSID[0]` and
   `aWIFI_KEY[0]` in the card's `dietpi-wifi.txt` and `AUTO_SETUP_NET_WIFI_ENABLED=1` in `dietpi.txt`.

**On a mini PC**, through the **Argus probe installer** stick (argus-probe `deploy/installer/`):
1. Once: write `argus-probe-installer.img.xz` (an argus-probe `installer/v*` release) to a USB stick
   of 4 GB or more with Rufus or balenaEtcher, and save DietPi's
   `DietPi_NativePC-UEFI-x86_64-Trixie.img.xz` (from dietpi.com, as downloaded) on it.
2. Per probe: download the wizard's `argus-kit-<proxy>.zip` and copy its `argus` folder onto the
   stick. A stick can carry several kits.
3. Boot the mini PC from the stick (cable in, Secure Boot off). It shows the disk it will write and
   writes only after Enter; it checks the copy, sets the kit's lines in DietPi's `dietpi.txt`, puts
   the script beside it, marks the kit used, and restarts into DietPi's first boot once the stick is
   pulled out. From there it is the same as a Pi.

The manual flow below stays available as a fallback (e.g. before the CA is mounted).

### Migrating a manually-enrolled proxy to `argus-probe`

A proxy you registered by hand (Phase-0 `gen-certs.sh` + the stock `zabbix-proxy` container) keeps
working - migration is **optional**, only to standardize on the self-enrolling image. It's safe
because enrolling an **existing proxy name** does a `proxy.update`, not a create, so the Zabbix
proxy record, its assigned hosts, and history are **preserved** (same `proxyid`). Steps, per site:

1. In Argus → **Probes → Add probe**, use the **same site name** so the proxy name matches exactly
   (e.g. site `site1` → `proxy-site1`). Copy the `docker run` / unRAID XML.
2. On the site host, **stop and remove the old** manual proxy container
   (`docker rm -f zbx-proxy-<site>`). Use a **fresh volume** for the new one (don't reuse the old
   `/var/lib/zabbix`), so it enrolls cleanly.
3. Run the new `argus-probe` container. It generates a new key + CSR, gets a fresh cert signed for
   `proxy-<site>`, and Argus **updates** the existing proxy (same issuer/subject pin) - the probe
   reconnects as the same proxy.
4. Confirm it's **online** in Probes. Then delete the old cert files (`ca.crt`, `proxy-<site>.*`)
   from the host - the new probe made its own.

There's a brief collection gap while you swap containers (two containers can't share one proxy
name at once). The old cert stays valid but unused; you can leave it or clean it up.

> **Storage note - two binds, no anonymous volume.** The stock Zabbix proxy image declares
> `/var/lib/zabbix/snmptraps` as a `VOLUME`, which Docker fills with an **anonymous volume** unless
> that exact subpath is mounted. The generated commands/templates therefore bind **both**
> `…/<probe>:/var/lib/zabbix` **and** `…/<probe>/snmptraps:/var/lib/zabbix/snmptraps`, so everything
> lands in your appdata folder and no stray volume is created. (A child image can't un-declare a
> parent's `VOLUME`, so binding the subpath is the fix.)

### Updating a probe (automatic)

The probe runs `ghcr.io/<owner>/argus-probe:latest`. An update is a plain image pull + container
recreate - **no re-enrollment**: the signed cert + `ca.crt` live on the persistent
`/var/lib/zabbix` volume, and the entrypoint skips enrollment whenever those certs already exist
(so the single-use token is never needed again). Options:

- **Argus** (recommended): the Updates page shows every probe's version against the probes' image channel
  and applies an update through the probe's updater sidecar (next section). No third-party
  auto-updater is needed or supported next to it.
- **unRAID**: the built-in *CA Auto Update* plugin updates the container on a schedule.
- **Manual / cron**: `docker pull …/argus-probe:latest && docker rm -f argus-proxy-<site> && docker run …`
  (same command you deployed with - the token env is harmless once certs exist).

Because the probe pins `:latest`, pushing a new `argus-probe` image to GHCR is enough for these to
pick it up. (Pin a specific tag instead if you'd rather gate probe updates - see below.)

### Fleet updates - Argus-coordinated (v0.4.8)

Argus is a **control plane** for probe versions: it holds a **fleet target** (Updates → Probes →
*Image channel*: `latest` or a recent release to pin, like `7.0.29-r1`) and shows each probe's running version
against it. Every probe self-reports its baked-in version every ~5 min over an outbound-only
check-in (a long-lived token issued at enrollment) - nothing inbound is opened.

- **What the sidecar checks before it swaps a container.** The pulled image must carry the digest
  Argus handed out with the tag, and a Sigstore signature from the one workflow allowed to have
  built it (the core's, the probe's or the updater's own build). An image pushed with a registry
  token rather than a build, or one with no signature, is refused and the running container is left
  as it is; the reason shows on the Updates page. Images older than core v0.8.13, probe r31 and
  updater 0.2.13 are unsigned, so a verifying sidecar will not move a container back to them.
  `ARGUS_VERIFY_SIGNATURES=0` on the sidecar keeps the digest check alone for a site with no route
  to Sigstore's public trust root.
- **Visibility + manual update (any deployment).** The Probes page flags drift, and the Updates
  page shows a `docker pull … && docker restart argus-<proxy>` for an outdated probe without a sidecar. No Docker
  socket involved. Version is shown even for probes that never check in (read from Zabbix).
- **Two containers: proxy + updater sidecar (the one self-update model).** Every Argus-driven probe
  is the proxy plus the shared **[argus-updater](https://github.com/g-guglielmi/argus-updater)** image
  in `probe-watch` mode as a sidecar. The sidecar holds the socket and recreates the proxy via the
  Docker Engine API on an **Update** (Updates page, or **Update all**) or a fleet-target change (rolling back if the new one fails),
  so **the proxy container never gets the socket** - the same principle as the core's updater. The
  Add-probe wizard's **Docker run** and **Compose** tabs both emit the two containers. Deploy the
  sidecar by hand next to a `docker run` proxy:
  ```
  docker run -d --name <proxy>-updater --restart unless-stopped \
    -v /var/run/docker.sock:/var/run/docker.sock \
    -v <proxy-data-dir>:/probe:ro \
    -e ARGUS_UPDATER_MODE=probe-watch -e ARGUS_PROXY_CONTAINER=<proxy-container-name> \
    ghcr.io/g-guglielmi/argus-updater:latest
  ```
  `<proxy-data-dir>` is the proxy's `/var/lib/zabbix` host path (holds the enrollment + check-in
  credential). Sidecar env: `ARGUS_UPDATE_INTERVAL` (poll seconds, default 300).
- **Updating the updater itself.** The sidecar can recreate itself too (via an ephemeral
  `probe-recreate` copy): its **Update** on the Updates page queues it, or your platform
  (Dockhand / `docker compose pull` / the VM's systemd unit) updates the small image. A sidecar asked
  for both gets them one check-in apart, the proxy first.
- **VM probes** run the same two containers as two systemd units (`argus-probe` + `argus-updater`),
  installed by the golden image and enabled together at enrollment - so a VM probe is Argus-managed
  like any other. See the argus-probe `deploy/probe-vm` README.
- **unRAID:** keep unRAID's native auto-update as the updater there (no sidecar app); Argus shows the
  installed version (from Zabbix) and the fleet target so you can see drift.

**Turning on exact version reporting for an older probe.** A probe enrolled before fleet updates has
no check-in token (enrollment mints it, and enrollment is skipped once the certs exist), so it won't
report its exact `-rN` version even after you update the image - it only shows the Zabbix version.
Fix it without re-enrolling: in **Probes**, click **Enable reporting** on that probe, then add the
one env var it gives you to the container (unRAID: *Edit → Add another variable*) and restart:
```
ARGUS_PROBE_TOKEN=<the token shown once>
```
The probe derives the check-in URL from its existing `ARGUS_ENROLL_URL`, so that single variable is
all it needs. On first boot it **saves the token to the data volume**, so you can **remove the env
var on a later run** and reporting keeps working (a fresh `ARGUS_PROBE_TOKEN` always wins, in case
you re-mint it).

The win over plain Watchtower/unRAID auto-update is **central pinning + fleet visibility + you decide
when a change rolls out**, with no third-party updater container.

**Versioning & tracking upstream Zabbix automatically.** The `argus-probe` image is a thin wrapper
over `zabbix/zabbix-proxy-sqlite3:alpine-7.0-latest`, and that base is baked in at *our* build time -
so probes only see new Zabbix once we rebuild + publish. It is versioned by the **Zabbix version it
ships plus a revision that counts every image built on it** - `probe/v<zabbix>-r<n>` (e.g.
`probe/v7.0.29-r1`, then `-r2` for a wrapper fix, then `7.0.30-r1` when Zabbix bumps). This is **decoupled from the app's
`vX.Y.Z` semver**: an app-only release never rebuilds or re-tags a probe.

A single CI job ([`probe-image.yml`](https://github.com/g-guglielmi/argus-probe/blob/main/.github/workflows/probe-image.yml),
in the **argus-probe** repo) owns that lifecycle from two triggers, with no manual step:

- **Upstream watch (daily schedule):** checks the base image; when its **digest** moves it rebuilds,
  pushes the rolling tags `:latest` + `:zabbix-<ver>` and cuts a Release: `-r1` when the **Zabbix
  version number** changes, the next revision (`-r<prev+1>`) when Zabbix published the same version
  again with refreshed Alpine packages. Every image that reaches `:latest` so has a version of its
  own, and Argus offers it like any other probe update.
- **Wrapper change (push to `deploy/probe-image/**`):** rebuilds and cuts a revision Release
  (`-r<prev+1>`) against the same Zabbix version.

Your probe hosts pick any of these up through the same Watchtower / unRAID / manual path above.

- **Gate updates by version:** pin `ghcr.io/<owner>/argus-probe:zabbix-7.0.29` (newest wrapper for
  that Zabbix line) or `:7.0.29-r1` (fully immutable) instead of `:latest`, and bump deliberately.
- **Major upgrades stay manual:** moving to a new Zabbix major/minor (7.2, the next LTS 8.0, …) is a
  deliberate `FROM` bump in `deploy/probe-image/Dockerfile`, done in lockstep with upgrading the
  Zabbix **server** (the proxy must match the server's major.minor). The watcher never does that.

### Security notes (before publishing Argus to the internet)

Enrollment was designed to be safe as a public endpoint, but mind these:

- **The enrollment token is a bootstrap secret.** It's 256-bit, single-use, time-limited, and
  revocable, and it only yields one proxy certificate for the site it's scoped to - but treat the
  generated `docker run` (which embeds it) like a password. Short TTLs are your friend.
- **`ARGUS_ENROLL_URL` must be HTTPS with a valid certificate.** The probe posts the token over it;
  `curl` verifies the cert (don't use `-k`). Terminate TLS at HAProxy with a real cert.
- **The CA private key is online** (mounted into Argus so it can sign). That's inherent to
  automated enrollment, but it means a compromise of the Argus host exposes the CA. To limit the
  blast radius, consider signing with an **intermediate CA** (root stays offline; Zabbix trusts the
  root; Argus holds only the intermediate - revoke/replace it without touching the root). The
  single-CA setup is fine to start; the intermediate is the hardening step for a public deployment.
- **Scope the Zabbix API token.** It needs super-admin for `proxy.create`; keep it Argus-only and
  rotate it if leaked (now easy from Settings).
- **A leaked probe key is cut off by re-keying the proxy**: there is no revocation list, the Zabbix
  server pins each proxy's certificate by issuer and subject only, and a leaf lasts two years
  (`gen-certs.sh`; the enrolled ones five). Delete the proxy in Zabbix (or change its subject pin)
  and enroll the site again with a fresh token; just re-enrolling leaves the old certificate valid.
- **Keep 10051 pinned.** The Zabbix server accepts proxies only by certificate issuer+subject, so
  exposing 10051 doesn't accept anonymous connections - but only publish it as far as remote sites
  need.

## Adding a new remote site later - manual (fallback)

The CA never changes - you only mint one new leaf:
1. `cd pki && ./gen-certs.sh <newsite>` - reuses the existing CA, leaves other certs untouched.
2. Copy `out/ca.crt` + `out/proxy-<newsite>.crt` + `out/proxy-<newsite>.key` to that probe (its key ONLY).
3. Deploy the probe: `probe/run-probe.sh <newsite> <core-host>` (or duplicate the unRAID XML, swapping the site name).
4. In the Zabbix UI: register active proxy `proxy-<newsite>`, certificate encryption,
   issuer `CN=Monitoring Core CA`, subject `CN=proxy-<newsite>`.

Never copy `ca.key` or another site's key to the probe.

## What Phase 0 deliberately does NOT include
- Auto-discovery / UniFi sweep (Phase 4) - here we hand-add one host to prove the path.
- The custom app / UI / notifier (Phases 1-5).
- The other 4 probes - clone steps 3-4 once site1 works.

## Files
| File | Purpose |
|---|---|
| `pki/gen-certs.sh` | Create CA + core cert + per-site probe certs |
| `core/setup-core.sh` | Install & configure Zabbix + PostgreSQL + TimescaleDB |
| `core/zabbix_server.conf.snippet` | TLS + DB + tuning settings for the server |
| `probe/run-probe.sh` | Parametrized `docker run` for a probe (active proxy, mTLS, 7-day buffer) |
| `unraid/zabbix-proxy-site1.xml` | unRAID Community Applications template for the site1 probe |
| `unraid/argus.xml` | unRAID Community Applications template for the Argus app (all env vars as fields) |
| `probe-image/Dockerfile` | Self-enrolling probe image (stock Zabbix proxy + first-boot enrollment) |
| `probe-image/entrypoint.sh` | Enrollment entrypoint: generate key/CSR, redeem token, write certs, start proxy |

## Troubleshooting / known issues

### TimescaleDB too new for Zabbix 7.0 (version regression)

**Symptoms**
- `zabbix-server` refuses to start; log shows:
  `Unsupported DB! timescaledb version 22901 is newer than 22899` /
  `TimescaleDB version is too new. Recommended version is up to TimescaleDB Community Edition 2.28.`
- Administration → Housekeeping shows: *"Unsupported TimescaleDB ... Should not be higher than 2.28."*
  and **compression cannot be enabled/managed** by Zabbix.

**Cause**
The TimescaleDB apt repo (packagecloud) ships ahead of what each Zabbix LTS certifies. On
this build the repo installed **2.29.1** while Zabbix **7.0.29** supports only up to **2.28.x**.
Zabbix gates on this: it won't manage native compression, and by default won't even start.
The ceiling moves with Zabbix's own minors (2.29 from 7.0.30, 2.30 from 7.0.32); the numbers
below are those of that build.

**Prevention (fresh installs)**
`setup-core.sh` auto-selects the newest release of the highest TimescaleDB line the Zabbix it
installs supports (2.28 up to 7.0.29, 2.29 from 7.0.30, 2.30 from 7.0.32), `apt-mark hold`s it,
**and** writes a priority-1001 APT pin (`/etc/apt/preferences.d/timescaledb-pin.pref`,
`Pin: version <line>.*`), so new cores never hit this. Afterwards the **Updates** page keeps it
current: the line's patch releases, and the next line once a Zabbix update supports it (Zabbix
records what it supports in its database, the host reads it there), each installed with the
database step and with the pin moved along. `AllowUnsupportedDBVersions=1` remains in
`zabbix_server.conf.snippet` as a safety net (lets the server *run* on an unsupported version,
but Zabbix still won't manage compression until you're on a line it supports).

**Why the pin as well as the hold.** A `hold` only stops `apt upgrade` / `full-upgrade`; an
explicit install or a GUI update manager (e.g. Linux Update Dashboard, PackageKit) can still
pull a later line. The priority-1001 pin removes every other line as a candidate, so *nothing*
upgrades past the pinned one - even "Upgrade All". To add it to a box that predates this change
(with the line that box is on):
```bash
sudo tee /etc/apt/preferences.d/timescaledb-pin.pref >/dev/null <<'PIN'
Package: timescaledb-2-*
Pin: version 2.28.*
Pin-Priority: 1001
PIN
apt-cache policy timescaledb-2-postgresql-17   # Candidate: should read 2.28.x, not 2.29
```

**Fix on a live box (what was done here - safe because the DB was empty).**
Downgrade TimescaleDB to the newest 2.28.x, pin it, then recreate the empty `zabbix` DB so the
extension is created at the supported version:
```bash
# 1. find newest supported 2.28.x (prints e.g. 2.28.3~debian13-1710)
TS_VER=$(apt-cache madison timescaledb-2-postgresql-17 | awk '{print $3}' | grep -E '^2\.28' | head -1); echo "$TS_VER"

# 2. stop server, downgrade + hold TimescaleDB, restart postgres
sudo systemctl stop zabbix-server && sudo apt-get install -y --allow-downgrades \
  timescaledb-2-postgresql-17=$TS_VER timescaledb-2-loader-postgresql-17=$TS_VER \
  && sudo apt-mark hold timescaledb-2-postgresql-17 timescaledb-2-loader-postgresql-17 \
  && sudo systemctl restart postgresql

# 3. recreate the empty DB + extension at 2.28
sudo -u postgres psql -c "DROP DATABASE zabbix WITH (FORCE);" \
  && sudo -u postgres createdb -O zabbix zabbix \
  && sudo -u postgres psql -d zabbix -c "CREATE EXTENSION IF NOT EXISTS timescaledb CASCADE;"

# 4. re-import Zabbix schema + Timescale hypertable conversion
zcat /usr/share/zabbix-sql-scripts/postgresql/server.sql.gz | sudo -u zabbix psql zabbix \
  && sudo -u zabbix psql zabbix -f "$(ls /usr/share/zabbix-sql-scripts/postgresql/timescaledb/schema.sql 2>/dev/null || ls /usr/share/zabbix-sql-scripts/postgresql/timescaledb.sql)"

# 5. start + verify (no "too new" line)
sudo systemctl start zabbix-server && sleep 3 && sudo tail -n 20 /var/log/zabbix/zabbix_server.log
```

**Aftermath - recreating the DB resets state stored in the DB:**
- Admin login goes back to `Admin` / `zabbix` → log in and change the password again.
- Per-user + system **timezone and theme** reset → User profile (theme/timezone) and
  Administration → General → GUI (system defaults).
- The frontend config file (`/etc/zabbix/web/zabbix.conf.php`) is untouched, so the DB
  connection and the `Monitoring` instance name survive.

Harmless output to ignore during the fix: `character varying ... does not follow best practices`
WARNINGs (Timescale hints), and any old-kernel `autoremove` note.
