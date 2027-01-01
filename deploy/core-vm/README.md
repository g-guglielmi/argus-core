# Argus core appliance golden image (`deploy/core-vm/`)

A self-installing **Debian 13 VM** that carries the entire monitoring core - **Zabbix 7.0** (server +
nginx frontend + agent2), **PostgreSQL + TimescaleDB**, and the **`argus`** + **`argus-updater`**
containers - and configures all of it on first boot through **one setup form**. Implements DESIGN
**§14d**; it is the core-side sibling of the probe golden image (argus-probe repo, `deploy/probe-vm/`)
and reuses its build pattern wholesale.

Import the disk, boot it on a DHCP network, browse to `http://<vm-ip>/`, fill in one page
(hostname · keyboard · timezone · admin email + password), and watch the live progress until
**"Your monitoring core is ready"**. No Zabbix frontend wizard, no token copy-pasting, no SQL.

**Download:** the first line of [the latest release](https://github.com/g-guglielmi/argus-core/releases/latest)
links the current image (OVA, qcow2, VHD). The image has releases of its own, `core-vm/vX.Y.Z`.

The **manual install path is still fully supported** (any apt distro, or Argus on a separate VM from
Zabbix) - see the repo README's *Option B* and [`deploy/README.md`](../README.md). Both paths install
the identical stack: the appliance image is built with the same
[`setup-core.sh`](../core/setup-core.sh) (in `SETUP_MODE=image`).

## What's here

| File | Purpose |
|------|---------|
| `argus-core-vm.pkr.hcl` | Packer template - builds the golden image (qcow2). |
| `build-seed/` | Build-only cloud-init seed so Packer can SSH into the base cloud image. |
| `scripts/provision.sh` | Bakes the stack into the image: `setup-core.sh SETUP_MODE=image` (Zabbix + PG/Timescale + OS patching), Docker, pre-pulled `argus`/`argus-updater` images, the units below. |
| `scripts/make-ova.sh` | Packages the built qcow2 into an OVA (stream-optimized VMDK + OVF + manifest). |
| `files/argus-core.service` | Runs the `argus` container from `/etc/argus-core/argus.env` (detached, Docker-restarted, updater-recreatable). |
| `files/argus-updater.service` | The socket-holding update sidecar in its core (file-channel) mode - one-click **Update** from the Argus Updates page. |
| `files/argus-firstboot.service` + `argus-core-firstboot.py` | The first-boot setup: one-form page on `http://<vm>/`, then a live progress page while it configures the whole core. Disables itself when done. |
| `files/argus-hostkeys.service` | Regenerates SSH host keys on first boot (they're stripped from the golden image). |
| `files/10-argus-dhcp.network` | systemd-networkd DHCP for the primary NIC (cloud-init is purged from the image). |
| `files/argus.env.example` | Reference for the `/etc/argus-core/argus.env` + `image.env` contract the setup writes. |

## What first boot actually does

The first page asks **What should this VM be?** A new core is the form below. **A core restored from
a backup** takes an archive (uploaded from the browser, or fetched from the SMB, NFS, rsync or S3
target the old core exported to), checks it before anything is changed, asks whether this is a
test restore or the new core, then sets the VM up and puts the backup on it with `argus-restore`,
step by step on the same progress page: see
[Restoring at first boot](../../docs/backup-and-restore.md#restoring-at-first-boot).

The setup page collects: **hostname**, **console keyboard layout**, **timezone**, and one
**administrator email + password** (under *Advanced*: a separate password per role, the Linux
username, and the Public URL). The timezone list is every zone of the VM's own zone database
(about 420 names, grouped by area, each with its country and its offset from UTC today) under a
search field: type a city, a country, an area or an offset (`rome`, `italy`, `asia`, `+05:30`).
It starts on the zone
of the browser you opened the page with. Then, step by step, with live progress and ground-truth
checks:

1. **System** - hostname, timezone, console keymap, and the **local Debian sudo user** (default
   `argus`) with the password you chose - your console and SSH access (password login over SSH is
   allowed for this account only; root and any other account take keys).
2. **Database** - PostgreSQL's connection limit for *this* VM and TimescaleDB's usage reporting off
   (`argus-size-zabbix`), `timescaledb-tune`
   against its RAM, then the `zabbix` role + database with a **generated password** (root-only in the
   configs, never shown), the Zabbix schema import (the long step), and the TimescaleDB conversion.
3. **PKI** - a private CA (`CN=Monitoring Core CA`, same convention as `deploy/pki/gen-certs.sh`) +
   the core server cert. The CA is mounted read-only into Argus, so **probe enrollment works out of
   the box**; Zabbix gets its mTLS server cert from day one.
4. **Zabbix** - `zabbix_server.conf` (DB + the TLS/tuning snippet, then the caches and process
   counts sized to the VM by `argus-size-zabbix`), the frontend `zabbix.conf.php`
   (what the browser wizard would have written - so the wizard never runs), nginx on **:8080**,
   php-fpm timezone, agent2 self-monitoring, services enabled.
5. **HTTPS** - a server certificate for this VM (its hostname and address) signed by the monitoring
   CA, and nginx on **:443** in front of Argus, which listens on the loopback only. Install
   `/docker/argus/pki/ca.crt` on your PCs and the browser warning goes away.
6. **Accounts** - signs in with the stock `Admin`/`zabbix`, **rotates the Admin password** to yours,
   creates the **`argus-svc`** super-admin machine account and mints its **API token** (Argus talks
   through this token; a human never sees or handles it - and rotating `Admin` later never breaks
   Argus), and sets housekeeping retention (history 30d, trends 2y, compression after 7d).
7. **Argus** - writes `/etc/argus-core/argus.env` (token, first-admin seed, generated
   `ARGUS_SECRET_KEY`, CA + update-dir mounts), starts the **`argus`** + **`argus-updater`**
   containers, waits for health, signs in as your admin and seeds **Public URL + timezone** and the
   trusted proxy (`127.0.0.1`, nginx) through the settings API (so they stay editable in the UI -
   not env-locked).
8. **Finish** - scrubs the one-time `ARGUS_ADMIN_PASSWORD` from `argus.env`, parks a
   **`:80 → https` redirect** on nginx (the setup page retires and `http://<vm>/` lands on Argus
   from then on), and disables the first-boot service.

Every step is **idempotent**: a failure shows red with the real error and offers **Retry** (same
answers, resumes at the failed step) or **Change the answers**; a reboot mid-setup resumes
automatically. The submitted answers are kept root-only under `/var/lib/argus-core-setup/` and
scrubbed of secrets once setup completes.

### The three credentials, and where they live

| Account | Created by | Password |
|---|---|---|
| Debian user (default `argus`) | step 1 | yours (Advanced: separate) - console + SSH |
| Zabbix `Admin` | step 5 (rotated from the default) | yours (Advanced: separate) - the Zabbix UI on `:8443` |
| Argus admin (your email) | step 6 (first-run seed) | yours (Advanced: separate) - Argus on `:8081` |

Machine-generated and never displayed: the **database password** (in `zabbix_server.conf` /
`zabbix.conf.php`, root-only), the **`argus-svc` API token** (in `argus.env`, root-only), and the
**at-rest encryption key**. Rotate any human password later without touching the others.

## The console menu

Logging in as the Debian user, at the hypervisor console or over SSH, opens a menu instead of a
shell prompt: the VM's address, gateway and DNS (DHCP or static), the web address, time sync, disk
usage, pending OS updates, and the state of PostgreSQL, Zabbix server, nginx, Docker and the two
containers. Below it, numbered actions: configure networking (DHCP or a static address, with a
safety revert when you change it over SSH), change the hostname, test connectivity, restart Argus,
the updater or Zabbix server, view logs, install OS updates, grow the disk after enlarging it in
the hypervisor, keyboard layout, the console password, reboot, power off, and **Open a shell** for
everything else (a normal bash; `sudo` asks your password there as usual). Ssh commands and scp
with the same account work unchanged.

**Docker commands take `sudo`.** The account is in the `sudo` group and deliberately *not* in
`docker`: membership of `docker` is root without a password (one `docker run` that mounts the host
is enough), and it would bypass the password and the log that `sudo` keeps. So from the shell it is
`sudo docker ps`, `sudo docker logs argus`, `sudo docker exec ...`; a plain `docker` command answers
"permission denied ... docker.sock" (and piped into `grep`, that answer is filtered away and the
output just looks empty). The menu's **View logs** shows the latest of Argus's, the updater's, Zabbix
server's, PostgreSQL's and nginx's logs without it.

The menu is `argus-console` from the core's host tools, so a core installed by hand has it too:
`sudo argus-console` (it runs as root: the Docker socket, networkd, the journal and apt are
root's). To get the same login behaviour as the appliance there, `sudo argus-console
--make-login-shell` wires the account that ran it; `--remove-login-shell` undoes it. Details in
DESIGN 14f.

## Folders

The containers keep their files in `/docker/<container name>`, like a manual install
([docs/folder-layout.md](../../docs/folder-layout.md)):

| Host folder | Mounted in | Holds |
|---|---|---|
| `/docker/argus` | `argus` as `/data` | Argus's database |
| `/docker/argus/pki` | `argus` as `/ca` and over `/data/pki`, both read-only | The CA the probes trust (root's, readable by the container's group) |
| `/docker/argus-update` | `argus` and `argus-updater` as `/update` | The self-update channel and the host's reports (OS updates, backups) |

The containers' settings are in `/etc/argus-core` (`argus.env`, `image.env`, root only); Zabbix,
PostgreSQL and nginx keep their usual places.

## Design notes

- **Same base and build as the probe image**: official Debian 13 **`generic`** cloud qcow2 (full
  driver set - the OVA must boot non-virtio hypervisors), Packer under TCG (runner-friendly),
  identity + build user stripped in the shutdown step, **cloud-init purged** from the deployed image
  (systemd-networkd DHCPs; the first-boot service does all configuration).
- **Native Zabbix, containerized Argus** - the exact layout the manual path installs and the one the
  reference deployment runs. Zabbix/PostgreSQL stay apt packages (patched-but-pinned, TimescaleDB
  held on a line that Zabbix supports); Argus + updater stay containers with the existing one-click
  self-update flow.
- **OS patching, core flavor** (DESIGN §14c): unattended-upgrades (security updates and Debian's point
  releases), **no auto-reboot** -
  the reboot is operator-scheduled from the Argus **Updates** page; the host reporter and
  reboot-window watcher are baked in via `setup-core.sh`.
- **Ports**: Argus on **:443** (https, via nginx; the container itself listens on `127.0.0.1:8081`
  only), Zabbix UI/API on **:8443** (https, the same certificate as Argus: for your browser and for
  an Argus running on another host, whose API token must not cross the LAN in clear) and on **:8080**
  (plain, for the VM itself and its containers only: `argus-web-guard`, DESIGN 14c), proxies
  inbound on **:10051**, and **:80** serves the setup page first, then a permanent redirect to Argus
  over https.
- **The setup page asks for a setup code** that the VM prints on its console (the hypervisor's
  console window, and the console login banner). Anyone on the network can reach the page; only
  someone who can see the console can use it. The code has no characters that read alike on a
  console (no 0/O, 1/I/L, 2/Z, 5/S, 6/G, 8/B); the page has one box per character (the hyphen is
  not typed, capitals don't matter, and a pasted code fills them all). It does not expire: the console shows a new one when the VM restarts before setup, or after
  10 wrong tries (the page says so). **No console?** Attach a CD/DVD labelled `ARGUSSEED`
  holding an `argus.env` with `ARGUS_SETUP_CODE=XXXX-XXXX` (`mkisofs -V ARGUSSEED -o code.iso dir/`)
  and the VM expects your code instead.
- The Argus container reaches the host's Zabbix frontend as `host.docker.internal` (mapped to the
  Docker bridge gateway) - stable across DHCP address changes.

## Building

CI (`.github/workflows/core-vm.yml`) builds it - `packer validate` on every push, and a full build on
**workflow_dispatch** or a **`core-vm/v*`** tag (which also publishes a GitHub Release with the image
assets). Outputs: `argus-core-vm.qcow2`, `argus-core-vm.vhd` (gzipped in the Release), and
`argus-core-vm.ova`. The disk is **100 GB thin-provisioned** (the shipped files stay small; history
grows into it).

Locally (needs Packer + QEMU):

```bash
cd deploy/core-vm
packer init argus-core-vm.pkr.hcl
packer build argus-core-vm.pkr.hcl        # -> output/argus-core-vm.qcow2
```

## Deploying

1. **Import the disk** - `argus-core-vm.ova` (VMware / VirtualBox / XCP-ng and XenServer: Xen
   Orchestra **Import → OVA** or XenCenter **Import**), `argus-core-vm.qcow2` (KVM/libvirt/Proxmox,
   and Nutanix AHV: a *Disk* image in Prism's Image Configuration, cloned into the VM's disk), or
   `argus-core-vm.vhd` (XCP-ng VDI import / Hyper-V Generation 1; gunzip first). Give it **2+ vCPU and 4+ GB RAM** (more for bigger fleets, §14b: every boot sizes Zabbix's caches
   and process counts, and PostgreSQL's memory, to the VM, so to grow it you shut it down, add RAM
   or cores, and start it).
2. **Boot it on a network with DHCP** and find its address (your hypervisor console shows it, or your
   DHCP leases). First boot needs DHCP - see *Scope* below for static addressing.
3. **Browse to `http://<vm-ip>/`**, type the **setup code** shown on the VM's console, fill in the
   form, and wait for *"Your monitoring core is ready"* (a few minutes; the schema import is the
   long step).
4. Sign in to **Argus at `https://<vm-ip>/`** (accept the certificate once, or install
   `/docker/argus/pki/ca.crt` on your PC), add your first probe (**Probes → Add probe** - the
   enrollment PKI already works), and take a **hypervisor snapshot**.

**Guest agent**: the image carries every hypervisor's guest agent and only the one of the hypervisor
it runs on starts, so the hypervisor shows the VM's addresses, OS and memory: xe-guest-utilities on XCP-ng and XenServer
(XenServer's own release, pinned by its checksum), open-vm-tools on VMware, qemu-guest-agent on KVM
(Proxmox, libvirt, Nutanix AHV; it runs when the VM has the QEMU guest agent channel, which
Proxmox adds with Options -> QEMU Guest Agent) and hyperv-daemons on Hyper-V. A core
VM built from an older image gets the one it needs with its next core update (`argus-guest-agent`, a
host tool); a core installed by hand is left alone, its guest agent is yours to pick.

Afterwards, `http://<vm-ip>/` redirects to Argus over https. The Zabbix UI stays available on
`https://<vm-ip>:8443` (user `Admin`) for engine-room work.

**Backups**: turn them on in **Settings -> Backups** (daily, encrypted, exported to SMB, NFS, rsync or
S3). The tools are in the image; a hypervisor snapshot is not a backup of the data on its own. To
rebuild after a disaster, import a new VM from this image, finish first boot with any values, and run
`sudo argus-restore restore <archive>`: [docs/backup-and-restore.md](../../docs/backup-and-restore.md).

**Your own certificate or FQDN**: either replace `/etc/nginx/argus/argus-web.crt` + `.key` and
reload nginx, or put your reverse proxy (HAProxy/nginx/Caddy) in front of `:443`, then update
**Settings → Public URL** and add the proxy's address to **Settings → Reverse proxy** (and
`ARGUS_RP_*` for passkeys in `/etc/argus-core/argus.env` + `systemctl restart argus-core`). Remote
probes additionally need **:10051** published/forwarded to the VM. The https front sends HSTS (six
months): once a browser trusts the VM's certificate it refuses a plain-http or click-through
visit from then on, so a replacement certificate must be trusted by the PCs before the old one
expires (the same CA signing it is enough).

**Certificate renewal**: the VM's own certificates renew themselves 30 days before their end, signed
again by the monitoring CA with the same names (`argus-cert-renew`, daily): the https front's and the
Zabbix server's, which every probe checks. PCs that trust the CA trust the renewed one, and probes need
nothing. A certificate of your own in `/etc/nginx/argus` is never touched: renew it yourself, and
`journalctl -t argus-cert-renew` reminds you 30 days ahead. The CA itself (ten years) is signed again
with its own key two years before its end: the probes take it at their check-in, and a system notice
says until when the PCs that trust the old one keep working (install the new
`/docker/argus/pki/ca.crt` on them before then).

## Scope / notes

- **First boot needs DHCP** (the chicken-and-egg is real: you reach the setup page by IP). To move to
  a static address afterwards, replace `/etc/systemd/network/10-argus-dhcp.network` with a static
  `.network` file (template in the DHCP file's comments) - or just give the VM a DHCP reservation.
- **Zabbix / PostgreSQL package upgrades stay deliberate** - security patches are automatic and
  TimescaleDB is pinned to a line the image's Zabbix supports, and held: its patch releases come
  through the **Updates** page, which stops Zabbix, installs them, updates the database and starts
  Zabbix again (never `apt upgrade` them by hand without the database step). When a Zabbix update
  brings support for a later TimescaleDB line, the same page offers it ("available, new line"):
  that one is always your click, wants a backup from the last 24 hours, and its way back is a
  restore, which puts the older line back by itself. For **Zabbix minors** (7.0.x) you can opt into a
  weekly update window on the **Updates** page (notify-only by default; a host timer
  applies same-major `zabbix-*` updates locally and restarts the server) - or keep running
  `apt upgrade` yourself. Major Zabbix upgrades and a major Debian upgrade stay manual; the
  latter is a re-image event, as with the probe VM.
- **Argus + updater track `:latest`** by default; pin tags in `/etc/argus-core/image.env` if you want
  a reboot never to move versions. In-app updates (the Updates page) work from day one via the baked
  updater sidecar.
- The setup form travels over plain HTTP on your LAN, once, like the probe's first-boot page - do the
  setup from the network you trust. The setup code keeps a bystander on that network from running it
  for you.
- SSH password login works for the administrator account only; root and anything else need a key.
- The image build installs Debian's pending updates, so an image is as current as the day it was
  built (Debian's own cloud image, its base, can be a point release behind). A VM made from an
  older image catches up by itself: two minutes after its setup or restore it installs Debian's
  pending updates once (security updates and point releases, the same rules as every day, DESIGN
  14c; services that use an updated library restart, the VM does not reboot), and the Updates
  page reads the result. `journalctl -t argus-first-patch` shows that run. Refresh the golden
  image periodically (quarterly / on a Debian point release) so new deployments ship
  already-patched.
