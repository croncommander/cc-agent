# cc-agent — Pre-built Binaries

Download the eight binaries and their checksums from the
[latest published release](https://github.com/croncommander/cc-agent/releases/latest).
Read the [2.6.0 release notes](2.6.0.md) to verify the signed provenance and update an older installation.
See the [2.5.1 release notes](2.5.1.md) for the Debian cron reload fix and
upgrade checks. This directory also contains historical notes and local
staging examples.

## Naming Convention

Binaries follow the format:

```
cc-agent-{VERSION}-{OS}-{ARCH}
```

Where:
- **VERSION**: Dashed version number (e.g. `2-6-0` for v2.6.0)
- **OS**: `linux`, `darwin` (macOS), `freebsd`
- **ARCH**: `amd64` and `arm64` on all three platforms, plus `386` on Linux and FreeBSD

## Example

```
cc-agent-2-6-0-linux-amd64      # Linux x86_64
cc-agent-2-6-0-linux-arm64      # Linux ARM64 (Raspberry Pi, AWS Graviton)
cc-agent-2-6-0-darwin-arm64     # macOS Apple Silicon
cc-agent-2-6-0-freebsd-amd64    # FreeBSD x86_64
```

## How These Are Built

The release workflow runs `make clean build` in a fresh checkout. The version is read from the root `VERSION` file and embedded into:

1. **Filename** — for release identification
2. **Binary** — via `go build -ldflags "-X main.Version=..."` so that `cc-agent --version` reports correctly
3. **Checksum** — an adjacent `.sha256` file generated with `sha256sum`

The release workflow verifies and publishes one signed attestation in
`provenance.json` for the binaries and checksums from the tagged build.

## Usage

For Linux x86-64, download the
[binary](https://github.com/croncommander/cc-agent/releases/download/v2.6.0/cc-agent-2-6-0-linux-amd64)
and [checksum](https://github.com/croncommander/cc-agent/releases/download/v2.6.0/cc-agent-2-6-0-linux-amd64.sha256)
into the same private directory. Also download `provenance.json` and [verify the provenance](2.6.0.md#verify-the-download) before running the binary.
The version check should print `cc-agent version 2.6.0`.

```bash
sha256sum -c cc-agent-2-6-0-linux-amd64.sha256 &&
  chmod 0755 cc-agent-2-6-0-linux-amd64 &&
  ./cc-agent-2-6-0-linux-amd64 --version
```

For a new Linux service, follow the [installer steps](../README.md#linux-service-installation)
and [verify the installation](../README.md#verify-a-linux-installation).
The verifier requires permission to restart the service. When
[upgrading an existing agent](https://croncommander.com/docs#update-agent),
review the [systemd publisher requirements](../README.md#managed-user-mode-on-systemd)
before replacing a binary. A binary alone does not install service units.
The [agent downloads](https://croncommander.com/#agent-downloads) include
both files for each target. macOS and FreeBSD require
[manual setup](https://croncommander.com/docs#manual-installation).

## Versioning

The version is managed centrally in `/VERSION` at the project root. Before
every build, review the changes and increase the version using semantic
versioning. Never deploy or publish a changed binary under a previously used
version.

To create a new release:

1. Review the changes and update `/VERSION` with the appropriate major, minor,
   or patch increase
2. Run `go test -race ./...`, build the full matrix with `make build` and verify all eight checksums
3. Merge the reviewed change, then tag the tested commit with a new, unused `v` tag matching `VERSION`
4. Push that tag and wait for the [release workflow](../.github/workflows/release.yml) to test, build and publish all eight binary and checksum pairs
5. Check each published asset and its digest, update the version and download links in `cc-site`,
   and test the automated installer on Linux before announcing the release

Files committed to this directory are staging artifacts; they do not make the
GitHub Release download URLs available by themselves.
