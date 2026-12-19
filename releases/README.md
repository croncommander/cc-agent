# cc-agent — Pre-built Binaries

Download the current binaries and checksums from [GitHub Releases](https://github.com/croncommander/cc-agent/releases/latest). This directory holds local staging examples and historical artifacts.

## Naming Convention

Binaries follow the format:

```
cc-agent-{VERSION}-{OS}-{ARCH}
```

Where:
- **VERSION**: Dashed version number (e.g. `2-4-0` for v2.4.0)
- **OS**: `linux`, `darwin` (macOS), `freebsd`
- **ARCH**: `amd64`, `arm64`, `386`

## Example

```
cc-agent-2-4-0-linux-amd64      # Linux x86_64
cc-agent-2-4-0-linux-arm64      # Linux ARM64 (Raspberry Pi, AWS Graviton)
cc-agent-2-4-0-darwin-arm64     # macOS Apple Silicon
cc-agent-2-4-0-freebsd-amd64    # FreeBSD x86_64
```

## How These Are Built

The release workflow runs `make clean build` in a fresh checkout. The version is read from the root `VERSION` file and embedded into:

1. **Filename** — for release identification
2. **Binary** — via `go build -ldflags "-X main.Version=..."` so that `cc-agent --version` reports correctly
3. **Checksum** — an adjacent `.sha256` file generated with `sha256sum`

## Usage

Download the appropriate binary for your platform, make it executable, and run:

```bash
sha256sum -c cc-agent-2-4-0-linux-amd64.sha256
chmod +x cc-agent-2-4-0-linux-amd64
sudo cp cc-agent-2-4-0-linux-amd64 /usr/local/bin/cc-agent
cc-agent --version
```

For the Linux service, follow the [reviewed installer steps](../README.md#linux-service-installation).
The [agent downloads](https://croncommander.com/#agent-downloads) include both files for each supported target.
macOS and FreeBSD require [manual setup](https://croncommander.com/docs#manual-installation).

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
