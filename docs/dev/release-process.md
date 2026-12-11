# Release process

Date: 2026-10-28

Status: runbook. Tagging, publishing and repository administration are done
by the operator, or by an agent on the operator's explicit instruction. The
operator builds the release archives locally from the tagged commit and
uploads them. Pushing the tag also starts the Release build workflow, which
builds the same archives, compares them with a published release and attests
provenance. See "The CI build and its provenance" below.

Related task: `task.self.add-version-command-and-release-build`.

## Prerequisites

Run this procedure in the public repository produced and verified with
[`public-repository-cut.md`](public-repository-cut.md). The checkout must have
Go 1.24 or newer, Python 3, Git, `sha256sum` and GitHub CLI (`gh`). Start from a
clean, tested release commit. The release builder reads only the commit at
`HEAD`; it never tags, pushes or uploads.

## Choose and tag the version

Use semantic versions. RePlan is alpha software, so releases remain in the
`v0.x.y` series until its compatibility promises justify `v1.0.0`.

```sh
version=v0.1.0
git status --short
git tag -a "$version" -m "RePlan $version"
git show --stat "$version"
```

Do not create the tag until the release commit has been reviewed and its CI
run has passed.

- Confirm changes to persisted project data follow
  [`file-format-compatibility.md`](../spec/file-format-compatibility.md), and
  add a frozen tagged fixture when the compatibility guard needs another
  release sample.

The default build version is the exact tag at `HEAD`; an untagged commit is
refused. `REPLAN_RELEASE_VERSION` is available for an explicit local preview.

## Build the archives locally

For new releases, put Go 1.26.12 on `PATH`. The committed
`.release-go-version` file pins the CLI archives and every distributable
agent kit. Both builders require that exact local patch release and disable
automatic Go toolchain switching. Ordinary source builds and `go install`
continue to use the module's Go 1.24 minimum.

Choose a new or empty output directory. The script builds the six supported
targets with CGO disabled and records the commit date as the build date.

```sh
export REPLAN_RELEASE_DIR="$PWD/dist/$version"
scripts/build-release.sh | tee "$REPLAN_RELEASE_DIR.build.json"
```

The JSON envelope lists each archive, byte size and SHA-256 checksum. The
directory also contains `SHA256SUMS`. A dirty worktree, including untracked
non-ignored files, is refused unless the operator explicitly sets
`REPLAN_RELEASE_ALLOW_DIRTY=1`; even then the archives are built from `HEAD`.

### Local preview without publication

From a clean checkout of the candidate commit, use a preview version and a
disposable output directory. This uses the production pin and release
packaging. It requires no tag, GitHub credentials or workflow run.

```sh
preview_dir="$(mktemp -d)"
REPLAN_RELEASE_VERSION=v0.0.0-preview \
  REPLAN_RELEASE_DIR="$preview_dir" scripts/build-release.sh
(cd "$preview_dir" && sha256sum --check SHA256SUMS)
```

### Rebuild a published tag locally

Use a clean detached checkout of the existing tag. Point `release_tools` at
a separate checkout containing the current release tooling. Run the resolver
from the historical checkout and put its exact Go version on `PATH` before
running the remaining commands.

```sh
export REPLAN_RELEASE_VERSION="$version"
export GOTOOLCHAIN=local
expected_go="$(python3 "$release_tools/scripts/lib/release_go.py" tag "$version")"
printf 'Required Go: %s\n' "$expected_go"
```

```sh
python3 "$release_tools/scripts/lib/release_go.py" check "$expected_go"
export REPLAN_RELEASE_DIR="$(mktemp -d)"
scripts/build-release.sh
diff "$published_sums" "$REPLAN_RELEASE_DIR/SHA256SUMS"
```

Set `published_sums` to the path of a separately obtained published manifest.
The resolver reads the pin committed at the selected tag. For tags before
the pin file, it requires a vetted tag and commit pair in
`scripts/lib/legacy-release-go.tsv`. The local audit found Go 1.24.1 in the
workflows from v0.3.0 through v0.5.10. v0.1.0 and v0.2.0 lack a release
workflow and use the original Go 1.24.1 documented for those releases.
The recorded v0.6.0 publication identifies commit `249c5bb` and verifies
Go 1.24.1 even in a clone where the tag is absent. Fetch that exact tag
before attempting a rebuild. A missing tag, a mismatched checkout or an
unmapped tag without a pin fails before building.

The historical check on 2026-12-11 matched all six CLI archives for every
published tag from v0.1.0 through v0.6.0 (102 archive checksums). The v0.6.0
agent kits are separate artifacts: all three embedded binaries matched.
The historical Windows kit ZIP matched after restoring the empty
`examples/small-team/.replan/write.lock` included in the original package,
in a disposable staging directory. The Linux kit tarballs did not match
byte for byte: their old packaging captured build-time timestamps and also
included that lock. The CLI archive comparison does not certify kit archive
reproducibility.

## Verify an archive

Check every archive and inspect one matching the current machine:

```sh
cd "$REPLAN_RELEASE_DIR"
sha256sum --check SHA256SUMS
tar -xzf "replan_${version}_linux_amd64.tar.gz"
"replan_${version}_linux_amd64/replan" version --format json
"replan_${version}_linux_amd64/replan" --version
```

The reported version and commit must match the tag and release commit. The
JSON also reports the build date, Go version, OS/architecture and current
RePlan project format version.

## Publish the GitHub release

Pushing the tag and creating the release publish the version; they need the
operator's go:

```sh
git push origin "$version"
gh release create "$version" \
  "$REPLAN_RELEASE_DIR"/replan_${version}_*.tar.gz \
  "$REPLAN_RELEASE_DIR"/replan_${version}_*.zip \
  "$REPLAN_RELEASE_DIR/SHA256SUMS" \
  --verify-tag --generate-notes --title "RePlan $version"
```

Review the generated notes and all uploaded assets in GitHub before announcing
the release.

## The CI build and its provenance

Pushing the tag also starts the `Release build` workflow
(`.github/workflows/release.yml`). It resolves the selected tag's
pin or vetted legacy mapping, verifies the installed Go patch version, then
runs `go test ./...` and builds the six archives with the tag's
`scripts/build-release.sh`. Go runs with `GOTOOLCHAIN=local` for the
entire job. The separate CI test job uses the Go version in
`.github/workflows/ci.yml`. Its `govulncheck` result applies to that
toolchain. The release workflow checks GitHub for a published release
and fails if the lookup fails or the published `SHA256SUMS` differs.
For an unpublished tag, compare the CI and local manifests before publishing:

```sh
gh run download --repo kogriv/replan --name release-archives --dir /tmp/ci-release <run id>
diff /tmp/ci-release/SHA256SUMS "$REPLAN_RELEASE_DIR/SHA256SUMS"
```

The workflow attests each archive and `SHA256SUMS` on a tag push.
When the checksums match, the attestation made in CI covers the
archives uploaded from the local build. Anyone can then check a download:

```sh
gh attestation verify "replan_${version}_linux_amd64.tar.gz" --repo kogriv/replan
```

Dispatch the current workflow and select the historical tag in its `tag`
input. The run uses that tag for the checkout and published comparison.
A manual run rebuilds that release and compares
it; with `attest` set it attests a published release, only after its archives
matched byte for byte. v0.2.0 was attested that way on 2026-10-30 (run
41038369789); v0.1.0 has no attestation.

## Install with Go

Once the repository is public and the tag has been pushed, users can install a
specific release directly from the module:

```sh
go install github.com/kogriv/replan/cmd/replan@v0.1.0
replan --version
```

`go install` does not receive release linker flags. A module download records
the requested module version but does not include VCS settings. The compact
line therefore reports the version, toolchain and platform without a commit or
date, for example `replan v0.1.0 (go1.24.1 linux/amd64)`. The JSON result keeps
the same fields as a release archive and reports `"commit": "unknown"` and
`"build_date": "unknown"`.
