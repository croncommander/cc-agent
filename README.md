![GitHub stars](https://img.shields.io/github/stars/croncommander/cc-agent?style=social)
![License](https://img.shields.io/github/license/croncommander/cc-agent)
[![cc-spec](https://img.shields.io/badge/spec-cc--spec-blue)](https://github.com/croncommander/cc-spec)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev)

# cc-agent

> Part of the **CronCommander** project — a control plane for cron jobs across your infrastructure.

CronCommander Agent is a lightweight Go binary that connects your servers to the CronCommander control plane. It gives you visibility and control over cron jobs without replacing cron itself.

## Features

- **Daemon Mode**: Long-lived agent using short HTTPS requests to `gateway.croncommander.com`
- **Cron synchronization** applies plan-eligible schedules to the dedicated user crontab or, on supported system-mode hosts, to `/etc/cron.d/croncommander`.
- **Cron Discovery**: Scans existing user and system cron sources for review and import
- **Execution Wrapper**: Reports exit codes and timing for managed jobs, with optional stdout and stderr capture
- **Bounded Durable Spool**: Retains reports across outages with configurable age, record, and byte limits
- **Execution modes** include dedicated user, system and monitor only.
- **Security Hardened**: No-new-privileges, minimal environment, controlled working directory
- **Version Injection**: Version is embedded at compile time via `-ldflags`

## Installation

Download the [latest published release](https://github.com/croncommander/cc-agent/releases/latest)
for your platform, its matching `.sha256` file and `provenance.json`.
[Verify the signed release](releases/2.6.0.md#verify-the-download) before running it. Read the
[2.5.1 release notes](releases/2.5.1.md) if you manage system schedules
on Debian. The [Linux installer](https://croncommander.com/install.sh)
and [installation verifier](https://croncommander.com/verify-install.sh)
pin their own versions. For an existing installation, see
[Update an agent](https://croncommander.com/docs#update-agent) before
replacing files. Preserve the service account, mode, configuration and private state.

### Linux service installation

Use a Linux host you administer with Bash, cron, root or sudo access and
one of systemd, OpenRC or SysV init. The installer supports x86-64, ARM64
and 32-bit x86. The commands below use curl. Allow outbound HTTPS to
`croncommander.com`, GitHub release assets and `gateway.croncommander.com`.
The installer needs curl or wget and either sha256sum or shasum.

Choose the execution mode **before installing**.

| Goal | Installer command | Requirements |
|---|---|---|
| Manage schedules as a dedicated user | `bash croncommander-install.sh` | Default. Reserve the entire `cc-agent-user` crontab. On systemd, check the [publisher requirements](#managed-user-mode-on-systemd) first. |
| Inventory readable cron entries only | `bash croncommander-install.sh --monitor-only` | Fresh host and service account. No schedule publication or managed execution. |
| Run every managed job as root | `bash croncommander-install.sh --configure-as-root` | OpenRC or SysV init only. Reserve `/etc/cron.d/croncommander` for the agent. The installer rejects system mode under systemd. |

1. Choose the correct workspace in the [console](https://console.croncommander.com/).
   Open **Connect a server**. The first **Default** workspace does not show
   an enrollment key at signup. If you have no saved key, choose **Rotate
   enrollment key**, type the exact workspace name and confirm. Rotation
   invalidates the previous enrollment key immediately. Copy the new key
   while it is visible and store it in a secret manager.
2. In a directory only you can access, download and inspect the script.

   ```bash
   curl -fsSLo croncommander-install.sh https://croncommander.com/install.sh
   less croncommander-install.sh
   ```

3. Run **one** command from the table above in Bash. The example below
   installs managed user mode. Paste the enrollment key at the hidden
   terminal prompt. For automation, inject `CC_API_KEY` into the Bash
   process using your secret manager. Keep secrets out of command history.

   ```bash
   bash croncommander-install.sh
   ```

4. Look for your hostname and a recent heartbeat in **Agents**. On a
   systemd host, check the service with `sudo systemctl status cc-agent`.
   For a managed installation, [verify the service](#verify-a-linux-installation)
   and confirm a harmless test job runs. In monitor-only mode, check the
   discovered inventory instead.

The installer checks the downloaded binary against its adjacent SHA-256
checksum and verifies its embedded version. In monitor-only mode, the
agent registers, sends heartbeats and reports readable inventory. It has
no publishing socket and cannot stop jobs left by an earlier installation.
Review existing schedules and credentials before changing any host's mode.

For an optional host label, set `CC_AGENT_NAME` to a unique 1–255 character
name at enrollment. Start with an ASCII letter or digit and use only
letters, digits, underscores, dots or hyphens. Set `CC_CAPTURE_OUTPUT=false`
to omit captured output from managed job reports. These options map to
`agent_name` and `capture_output` in YAML. Discovery still sends commands.

### Managed user mode on systemd

The installer checks for Debian-style `/usr/bin/crontab`
(`root:crontab`, 2755) and `/var/spool/cron/crontabs` (`root:crontab`, 1730)
before enrollment. Other layouts, including setuid-root utilities, are
rejected for managed user mode. On a fresh host, choose monitor-only mode
if you need inventory alone. Keep distribution permissions and the systemd
sandbox intact. Do not add the daemon to the crontab group or grant it
write access to the whole `/etc/cron.d` directory.

The daemon keeps its private group, `ProtectSystem=strict` and
`NoNewPrivileges=yes`. Its only persistent writable path is the private
agent state directory. The root-owned `cc-agent-cron.socket` dispatches
one request per service instance as `cc-agent-user` with the `crontab`
group. Only this helper can write to the protected spool. It authenticates
the local peer UID, runs a fixed `/usr/bin/crontab -l` or `/usr/bin/crontab -`
without a shell or account selector, and refuses an existing nonempty
crontab lacking the CronCommander header. Reserve the entire account and
its crontab for the agent. Jobs run as this same user, so allow only trusted
operators to schedule commands. The helper accepts up to 1,000 five-field
jobs, 4 KiB per command, 2 MiB per request and 1 MiB per crontab.
Commands and crontab diagnostics are omitted from helper errors.

Check `sudo systemctl status cc-agent-cron.socket cc-agent` on a managed
systemd host. The service runs a read-only check on startup and refuses
to start if the helper cannot list schedules. A binary-only update from
an older service definition does not install these units. Check the
[systemd setup](https://croncommander.com/docs#managed-user) before
relying on schedule publication.

### Verify a Linux installation

Use the verifier with an installation created by the Linux installer.
It requires root, curl and sha256sum. In a private directory, download and
inspect the script first. **The final command restarts the agent once.**
Run it between jobs, only when a restart is safe.

```bash
curl -fsSLo croncommander-verify.sh https://croncommander.com/verify-install.sh
less croncommander-verify.sh
sudo bash croncommander-verify.sh --restart
```

The verifier checks the published digest, binary version, permissions,
service configuration, boot enablement and recovery after restart. On
systemd it also checks the user-mode publisher or confirms that monitor
mode has none. To check a specific version, use `CC_AGENT_VERSION` for the
verifier. The installer uses a different variable, `CC_VERSION`.

Neither a heartbeat nor the verifier proves that cron executed a job.
On a managed host, run a harmless test schedule and confirm its exit code
and timestamp in **Activity**. Repeat after reboot. On a monitor-only host,
check the last heartbeat and inventory instead.

### Signed manual upgrades on Linux

Only builds listing `--upgrade` in `cc-agent --help` support this command.
The 2.5.1 binary and earlier builds require a manual installation.
Do not enable unattended upgrades. Run the following in a maintenance window
only after reviewing the target release notes and backing up the current
binary. Use the existing [manual instructions](https://croncommander.com/docs#update-agent)
for a custom layout, an older unsigned release or another OS.

```sh
sudo /usr/local/bin/cc-agent --upgrade
```

By default the command checks GitHub's latest stable release. Add
`--to X.Y.Z` to select an exact higher stable version in the same major
line. It accepts a standard active systemd installation, a root-owned 0755
binary, and a recent root-owned GitHub CLI at `/usr/bin/gh` with
`attestation verify` support. It requires access to GitHub release assets
and Sigstore trust data. It does not forward account credentials. Neither
the daemon nor jobs invoke this command.

The updater downloads the native Linux binary and its provenance into a
private directory. It verifies the release repository, tag, workflow and
GitHub-hosted builder using [GitHub attestations](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations).
It checks the reported version only after verification. Missing provenance
stops installation. The replacement preserves the existing agent identity,
queue and configuration. It does not install new service units or migrate
configuration. The old binary is retained during the service restart.
If the local process exits or restarts during the startup check, the updater
attempts to restore the previous executable and restart it.

Check the console heartbeat and the next job result separately. A healthy
local service cannot prove that the gateway received an execution.
If an interrupted update leaves `/usr/local/bin/cc-agent.previous`, check
the version, service and logs before proceeding. A new upgrade refuses to
overwrite that recovery copy.

### Optional staged update notices

A Linux build that supports the new update notice extension can log a
release advisory during a daily UTC window. The gateway must have an active
campaign. Keep this section out of 2.5.1 and earlier configuration files.
They reject unknown keys. Remove it before reverting to those versions.

```yaml
update_notices:
  channel: patch
  start_utc: "23:30"
  minutes: 90
```

This example accepts newer patches in the installed minor line between
23:30 and 01:00 UTC. Use `stable` for newer stable versions in the same
major line. Minutes range from 15 to 1,440. Omit the section to opt out.
The gateway sends only version data on the existing authenticated poll.
An absent, invalid or expired advisory has no effect on schedules or
heartbeats. The agent reports an eligible version once per process, with
at least one hour between different notices. Manual installation remains
required. It never uses the notice to download software, change a job,
restart the daemon or register a new machine.

### Opt-in Linux patch installer under test

The default is manual. The standard installer does not install a timer or
create a policy. The 2.5.1 release has no scheduled installer. Leave the
units in `packaging/systemd` disabled until a signed CronCommander release
has passed its canary and rollback checks.

A deployment that explicitly opts in runs a separate, restricted systemd
oneshot. It requires a root-owned 0600 policy at
`/etc/croncommander/patch-policy.json` with these exact fields and order.

```json
{"version":1,"allow":"patch","startUTC":"23:30","minutes":120}
```

The example permits patch versions within the same major and minor line
between 23:30 and 01:30 UTC. Duration must be 90 to 1,440 minutes. Only
the oneshot can use the separate root-only rollout state. Exclude
`/var/lib/cc-agent-updates` from machine images so clones pick different
slots. Changing a gateway setting or enabling update notices cannot opt
a host in.

During its daily slot the installer checks a public stop control without
sending a host identifier or token. It skips missed slots. The control
cannot override the local policy, change download locations or bypass
signature checks. The installer checks both policies again before
restarting. A download has at most three tries for a target, with increasing
delays and jitter. A failed activation requires operator review.
To suspend future checks stop the timer and remove the policy. Let any
restart already in progress finish and verify the service and its heartbeat.

### Manual download and verification

For Linux x86-64, download all three files in a private directory. Verify
the checksum and the signed build using a current GitHub CLI. Stop if any command fails.

```bash
release=https://github.com/croncommander/cc-agent/releases/download/v2.6.0
binary=cc-agent-2-6-0-linux-amd64
curl -fsSLO "$release/$binary" &&
  curl -fsSLO "$release/$binary.sha256" &&
  curl -fsSLO "$release/provenance.json" &&
  sha256sum -c "$binary.sha256" &&
  gh attestation verify "$binary" --bundle provenance.json \
    --repo croncommander/cc-agent --hostname github.com \
    --signer-workflow croncommander/cc-agent/.github/workflows/release.yml \
    --source-ref refs/tags/v2.6.0 --deny-self-hosted-runners \
    --predicate-type https://slsa.dev/provenance/v1
```

If you build from source with `make build`, the binaries and checksums
are in `bin/`. A checksum verifies file integrity. It does not configure
an execution account, state directory, cron access or boot service.

FreeBSD and macOS require manual service configuration. Follow the
[platform-specific setup instructions](https://croncommander.com/docs#manual-installation)
for the correct binary, ownership and permissions. Protect the enrollment
key, agent state and report queue from other users.

## Usage

### Daemon Mode

The agent runs as a daemon, polling the CronCommander gateway with a randomized
30-90 second interval:

```bash
cc-agent daemon --config /etc/croncommander/config.yaml
```

### Exec Mode

The `exec` subcommand wraps job execution for reporting. It is called automatically by cron — not by users directly:

```bash
cc-agent exec --job-id abc123 -- /path/to/script.sh arg1 arg2
```

This captures:
- Start time and duration
- Exit code
- stdout/stderr output when enabled (capped at 256 KiB each)
- Executing user and UID

### Discovery

The daemon scans after registration and then on the configured discovery
interval (24 hours by default). Run an on-demand scan with:

```bash
cc-agent discover --config /etc/croncommander/config.yaml
```

User mode scans the agent user's crontab. System mode also scans
`/etc/crontab` and `/etc/cron.d`, excluding CronCommander-managed entries.
Monitor mode checks accessible sources only. A restricted personal crontab
can be omitted while readable system entries are still reported. Discovery
skips links and backup names in the system cron directory. A scan fails if
it cannot read any source. A missing entry in such an inventory does not
prove that a job is absent.

### Version

```bash
cc-agent --version
```

## Security

CronCommander Agent is designed with security as a first-class concern:

| Feature | Description |
|---------|-------------|
| **User Mode (default)** | Agent runs as `cc-agent-user`, manages its own crontab only |
| **Monitor Mode (2.5.0+)** | No schedule publication or managed execution |
| **System Mode** | Opt-in root mode for `/etc/cron.d` management |
| **No-new-privileges** | Uses `PR_SET_NO_NEW_PRIVS` to prevent setuid escalation (Linux 3.5+) |
| **Minimal environment** | Only PATH, HOME, LANG, and LC_ALL are set |
| **Controlled working directory** | Jobs execute in `/var/lib/croncommander` |
| **Systemd hardening** | ProtectSystem=strict, ProtectHome=yes, NoNewPrivileges=yes |

For more details, see [Security Documentation](https://croncommander.com/docs#security).

## Configuration

The agent is configured via YAML file:

```yaml
# Workspace API key for authentication
api_key: your-workspace-api-key

# HTTPS gateway origin
server_url: https://gateway.croncommander.com

# Agent-scoped credential, manifest state, and durable report queue
state_file: /var/lib/croncommander/agent-state.json
spool_dir: /var/lib/croncommander/spool

# Durable report queue bounds (oldest reports are evicted first)
spool_max_bytes: 268435456
spool_max_records: 10000
spool_retention: 720h

# Local development only; leave false in production
allow_insecure_http: false

# user (default), system or monitor (2.5.0+, fresh installations)
execution_mode: user

# Optional 2.5.0+ settings. Set the alias only on first enrollment.
# agent_name: db-madrid-02
capture_output: true

# Full host cron scan interval (minimum 5m)
discovery_interval: 24h

# Read-only managed-entry observations, Linux system mode only
drift_enabled: false
```

Default config location: `/etc/croncommander/config.yaml`

### Fleet enrollment and privacy in 2.5.0 and later

Every installation has a separate private state file. Keep the 0600 file and
its 0700 directory across upgrades. Exclude both state and spool from server
images. A random proof saved before the initial request allows recovery if
that response is lost. After successful enrollment the token replaces the
proof. A duplicate host name from another installation returns HTTP 409.
Check the account limit, restore the right machine's state or use a unique
alias for a new installation. Never copy a token from a different host.
Stagger enrollments and reserve capacity for retries. The default limit is
ten attempts per workspace per ten minutes. Retry-After is honored with
jitter up to a one-hour base delay. Local reports cannot bypass that wait.

The service reads the host zone at startup and sends an optional IANA name
on polls. Restart after a zone change. Unsupported zones stay unconfirmed.
YAML with unknown keys, invalid types or multiple documents fails closed.
Keep exactly one document and review custom fields before upgrading.

Set `capture_output: false` and restart to discard stdout and stderr. The
agent requests a fresh manifest when that policy changes. Verify the new
wrappers include `--no-output` before running sensitive tasks. The daemon
also filters output before local spooling and transmission, including
retries. Pre-existing spool files are not immediately erased, and old
wrappers may still write fallback files while disconnected. Exit code,
duration, identity, command and discovery inventory still reach the service.
Keep secrets out of command lines. Configure server-side retention separately.

### Check a schedule locally on Linux

This option is available in builds that list `check-schedule` in
`cc-agent --help`. Older versions reject unknown YAML keys. Leave it off
until both the daemon and, where used, the dedicated publisher have been
updated. Remove the key before rolling back to an older binary.

On a systemd **managed user** installation or an existing Linux **system**
installation, set `local_schedule_check: true` in the agent YAML and restart
the service. The next normal publication stores a keyed digest of the
rendered crontab in private state. Turning on the check will never rewrite a
schedule or treat an existing file as approved. Monitor-only agents do not
publish or compare schedules. No additional privileges are needed.

The daemon checks after ordinary polling cycles, at most once per minute
between publications. It logs changes in status to its service log without
commands, output or keys. It checks all rendered bytes, including comments
and environment lines. A difference needs review and need not be malicious.
No extra gateway requests are sent. To check now from an SSH session, use
the same identity as the agent. On the dedicated systemd installation, run

```sh
sudo -u cc-agent-user /usr/local/bin/cc-agent check-schedule
```

If the console shows one modified entry, you can also supply its job ID
and the exact five numeric fields from the last publication. For example,

```sh
sudo -u cc-agent-user /usr/local/bin/cc-agent check-schedule \
  --job-id 22222222-2222-4222-8222-222222222222 --expected '0 2 * * *'
```

The comparison works in memory. It shows the two schedule strings on this
terminal only when substituting the expected schedule would reproduce the
entire last publication byte for byte. It suppresses the comparison for an
extra edit, an unknown job, an ambiguous entry or an unsupported schedule.
It never prints commands or sends anything to the console. A schedule-only
difference still exits nonzero. The numeric format supports the usual
asterisks, lists, ranges and steps with single spaces between fields.
The check does not validate the cron expression or explain who made a change.

A matching result exits successfully. A difference, missing reference,
unsafe file or unavailable publisher exits nonzero. Read the message to
distinguish them. If a change was intentional, review the job in the
[console](https://console.croncommander.com/) before publishing a new
schedule. The checker cannot attribute a change, prove a job ran, repair
the file, or write to other terminal sessions. It is independent of the
optional gateway observation protocol below.

#### See a local edit while you work

On the standard Debian systemd installation, the optional
[watch unit](packaging/systemd/cc-agent-schedule.path) starts a separate
[read-only comparison](packaging/systemd/cc-agent-schedule.service) after
a change to the dedicated user's crontab. This works independently of the
gateway. It requires the updated binary with `check-schedule --log-change`,
the standard publisher socket, the standard config file and a working
local check. The standard installer leaves the watcher disabled.

First confirm that the manual check above succeeds. Use the reviewed units
that match the installed release, from its source directory. Verify
that the crontab is at `/var/spool/cron/crontabs/cc-agent-user` and that the
distribution supports the unit settings. Do not enable this on shared
accounts, other spool layouts or inventory-only hosts.

```sh
sudo install -o root -g root -m 0644 packaging/systemd/cc-agent-schedule.path /etc/systemd/system/
sudo install -o root -g root -m 0644 packaging/systemd/cc-agent-schedule.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now cc-agent-schedule.path
sudo journalctl -fu cc-agent-schedule.service -o cat
```

The last command follows the local service log in your SSH terminal.
Close it with Ctrl+C. A detected difference is a completed inspection.
Missing references and failed reads report errors. The service runs as
the dedicated user with no network connectivity outside its local socket.
A short delay lets the publisher finish saving its reference. Checks can
coalesce. After a burst, check the path unit status and investigate any
rate-limit failure before restarting it. The daemon keeps its periodic
comparison. To disable the extra watcher, run
`sudo systemctl disable --now cc-agent-schedule.path`.

These checks compare what is on disk at inspection time. They cannot catch
every fleeting edit or stop cron from executing changed content. Review
unexpected edits in Jobs. They never restore files, change credentials,
send a ping, or write to another person's terminal.

### Managed cron observations

Read-only [crontab drift checks](https://croncommander.com/docs#drift)
are off by default. Keep your existing execution mode. Restart after
opting in and wait for an unexpired challenge on an ordinary poll.

- **Linux system mode** uses `drift_enabled: true` for v1. Only use this
  on an existing compatible root installation with an approved workspace.
- **Dedicated Linux user mode** can use `user_drift_enabled: true` in this
  source version for v2. This requires the standard systemd publisher,
  a matching gateway and explicit approval of the workspace for v2 as
  well as v1. Do not add this setting to 2.5.1 or earlier. Local-only
  checks are independent. Shared accounts, monitor-only installations,
  macOS and FreeBSD cannot participate.

Installing a binary, enabling local checks or enabling v1 never opts
a dedicated user into remote observations.

The service account must own the private state directory (0700) and state
file (0600). Before relying on observations, verify normal manifest updates
on the host. Atomic publication needs to create `croncommander.tmp`
alongside the final file in `/etc/cron.d`. The systemd installer rejects
system mode because its sandbox prevents that operation. Do not weaken
the sandbox or switch to root just to enable drift checks.

The agent records expected fingerprints during the next normal deployment
of a changed manifest. Until then an upgraded agent reports `UNKNOWN`.
It never forces a rewrite to initialize a baseline. Each requested check
reads only the dedicated crontab through the verified socket (v2) or
`/etc/cron.d/croncommander` (v1). It sends keyed fingerprints for known
managed entries and a count of unexpected wrappers. The local key stays in
the private agent state. Unreadable, ambiguous or oversized data produces
`UNKNOWN`. Limits are 1 MiB per file, 8 KiB per line, 1,000 definitions and
1,000 observed wrappers. One pending report survives restarts and retries
with the same observation ID during its short validity window.

Observation does not check environment directives, the cron daemon or other
files and never repairs edits. Ordinary changed manifests still replace
the dedicated schedule. Reserve it exclusively for managed jobs.

## Building

### Requirements

- Go 1.25+
- The repository `VERSION` file (read automatically by the Makefile)

### Version Review

Before every agent build, review the changes since the previous build and
increase the repository `VERSION` value using semantic versioning:

- Patch for backward-compatible fixes
- Minor for backward-compatible features
- Major for breaking changes

Do not distribute or deploy a changed agent binary under a previously used
version. The build embeds this value in the binary and reports it to
CronCommander during registration and polling.

### Build

```bash
make build
```

Produces versioned binaries and adjacent checksum files in `bin/`, e.g.
`cc-agent-2-6-0-linux-amd64` and
`cc-agent-2-6-0-linux-amd64.sha256`.

For the local Docker Compose agents, build and sync the Linux amd64 artifact:

```bash
make local-linux-amd64
```

### Stage local artifacts

```bash
make publish
```

Copies binaries and checksums to `releases/` and `../build/` for local
development. A matching Git tag triggers the [public release workflow](.github/workflows/release.yml).
Follow the [release checklist](releases/README.md#versioning) before tagging.

### Testing

```bash
go test ./...
```

## Architecture

### Governance and effective manifests

Ownership, workspace roles, and Agency approvals are enforced in `cc-server`.
Pending or rejected proposals never change the effective job manifest. After
independent approval, the listener returns the committed definition through the
existing HTTPS v2 poll protocol. Approved disable/delete operations remove the
job on the next successful poll; previously installed cron remains in effect
while a proposal is pending or the gateway is unreachable. No agent upgrade or
new protocol is required for this governance rollout.

```
┌─────────────────────────────────────────────────────────┐
│  Host/Container                                         │
│                                                         │
│  ┌──────────────┐    ┌─────────────────────────────┐   │
│  │  cc-agent    │◄───│  /etc/cron.d/croncommander  │   │
│  │  (daemon)    │    └─────────────────────────────┘   │
│  │              │                                       │
│  │ HTTPS poller │    ┌─────────────────────────────┐   │
│  │ and spool    │◄───│  cc-agent exec              │   │
│  │              │    │  (reports via Unix socket)  │   │
│  └──────┬───────┘    └─────────────────────────────┘   │
│         │                                               │
└─────────┼───────────────────────────────────────────────┘
          │
          ▼
┌─────────────────────┐
│  CronCommander      │
│  Gateway             │
│  (gateway.           │
│   croncommander.com) │
└─────────────────────┘
```

## License

Apache-2.0 — see [LICENSE](LICENSE)

## Project

Part of the **CronCommander** project — a control plane for cron jobs across your infrastructure.

- Website: https://croncommander.com
- Documentation: https://croncommander.com/docs
- Pricing: https://croncommander.com/pricing
- GitHub: https://github.com/croncommander
