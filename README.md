![GitHub stars](https://img.shields.io/github/stars/croncommander/cc-agent?style=social)
![License](https://img.shields.io/github/license/croncommander/cc-agent)
[![cc-spec](https://img.shields.io/badge/spec-cc--spec-blue)](https://github.com/croncommander/cc-spec)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev)

# cc-agent

> Part of the **CronCommander** project — a control plane for cron jobs across your infrastructure.

CronCommander Agent is a lightweight Go binary that connects your servers to the CronCommander control plane. It gives you visibility and control over cron jobs without replacing cron itself.

## Features

- **Daemon Mode**: Long-lived agent using short HTTPS requests to `gateway.croncommander.com`
- **Cron Synchronization**: Receives the deterministic, plan-eligible job manifest from the server and writes it to `/etc/cron.d/croncommander`. Plan enforcement stays in the control plane, so jobs suppressed after a downgrade are not deleted by the agent.
- **Cron Discovery**: Scans existing user and system cron sources for review and import
- **Execution Wrapper**: Wraps each job to capture stdout/stderr, exit codes, and timing
- **Bounded Durable Spool**: Retains reports across outages with configurable age, record, and byte limits
- **Dual Modes**: User Mode (unprivileged, manages its own crontab) or System Mode (root, manages `/etc/cron.d`)
- **Security Hardened**: No-new-privileges, minimal environment, controlled working directory
- **Version Injection**: Version is embedded at compile time via `-ldflags`

## Installation

The [v2.4.0 release](https://github.com/croncommander/cc-agent/releases/tag/v2.4.0)
includes a binary and a matching `.sha256` file for each supported platform.

### Linux service installation

Use a host you administer with Bash, cron, systemd, OpenRC or SysV init,
and root or sudo access. The installer supports x86-64, ARM64 and 32-bit
x86. It needs curl or wget and either sha256sum or shasum. Allow outbound
HTTPS to GitHub release assets and `gateway.croncommander.com`.

1. Choose the correct workspace in Console. Open **Connect a server** or
   **Settings → Workspace API Key**, depending on your console version.
   If your initial **Default** workspace has no saved enrollment key, rotate
   it and copy the new key. Rotation invalidates the previous enrollment
   key immediately. Store the new key in a secret manager.
2. In a directory only you can access, download and inspect the script.

   ```bash
   curl -fsSLo croncommander-install.sh https://croncommander.com/install.sh
   less croncommander-install.sh
   ```

3. Run the reviewed script in Bash. Paste the enrollment key at the hidden
   terminal prompt. For automation, inject `CC_API_KEY` into the Bash
   process using your secret manager. Keep secrets out of command history.

   ```bash
   bash croncommander-install.sh
   ```

4. Look for your hostname and a recent heartbeat in **Agents**. On a
   systemd host, check the service with `sudo systemctl status cc-agent`.
   Inspect the first scheduled run in **Activity**.

The installer fetches the agent and its adjacent SHA-256 checksum and
verifies the download before replacing an installed binary. The default
service runs as `cc-agent-user`. Reserve that account for CronCommander
because a schedule update can replace its entire crontab. Only append
`--configure-as-root` if you intend every managed job to run as root
through `/etc/cron.d/croncommander`.

### Manual download and verification

For Linux x86-64, the following commands download both files and check
the binary in the same directory. Stop if any command fails.

```bash
release=https://github.com/croncommander/cc-agent/releases/download/v2.4.0
binary=cc-agent-2-4-0-linux-amd64
curl -fsSLO "$release/$binary" &&
  curl -fsSLO "$release/$binary.sha256" &&
  sha256sum -c "$binary.sha256"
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
- stdout/stderr output (capped at 256KB each)
- Executing user and UID

### Discovery

The daemon scans after registration and then on the configured discovery
interval (24 hours by default). Run an on-demand scan with:

```bash
cc-agent discover --config /etc/croncommander/config.yaml
```

User mode scans the agent user's crontab. System mode also scans
`/etc/crontab` and `/etc/cron.d`, excluding CronCommander-managed entries.

### Version

```bash
cc-agent --version
```

## Security

CronCommander Agent is designed with security as a first-class concern:

| Feature | Description |
|---------|-------------|
| **User Mode (default)** | Agent runs as `cc-agent-user`, manages its own crontab only |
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

# Execution mode: "user" (default) or "system"
execution_mode: user

# Full host cron scan interval (minimum 5m)
discovery_interval: 24h

# Read-only managed-entry observations, Linux system mode only
drift_enabled: false
```

Default config location: `/etc/croncommander/config.yaml`

### Managed cron observations

Version 2.4.0 adds optional, read-only drift checks. They are off by default.
On an existing Linux system-mode installation, set `drift_enabled: true`
and restart the service to advertise observation v1 on ordinary polls.
The gateway must also enable the workspace and issue an unexpired request.
User mode and other operating systems never advertise it. Discovery remains
separate. Keep the existing execution mode when upgrading.

The service account must own the private state directory (0700) and state
file (0600). Before relying on observations, verify normal manifest updates
on the host. A systemd sandbox that only permits writing the final file
can block the temporary file and atomic rename in `/etc/cron.d`.

The agent records expected fingerprints during the next normal deployment
of a changed manifest. Until then an upgraded agent reports `UNKNOWN`.
It never forces a rewrite to initialize a baseline. Each requested check
reads only `/etc/cron.d/croncommander` and sends keyed fingerprints for known
managed entries and a count of unexpected wrappers. The local key stays in
the private agent state. Unreadable, ambiguous or oversized data produces
`UNKNOWN`. Limits are 1 MiB per file, 8 KiB per line, 1,000 definitions and
1,000 observed wrappers. One pending report survives restarts and retries
with the same observation ID during its short validity window.

Observation does not check environment directives, the cron daemon or other
files and never repairs edits. Ordinary changed manifests still replace
the dedicated system file. Use that file exclusively for managed jobs.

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
`cc-agent-2-4-0-linux-amd64` and
`cc-agent-2-4-0-linux-amd64.sha256`.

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
- Documentation: https://croncommander.com/docs.html
- Pricing: https://croncommander.com/pricing.html
- GitHub: https://github.com/croncommander
