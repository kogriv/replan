# Release process

Date: 2026-10-28

Status: runbook. Tagging, publishing and repository administration are done
by the operator, or by an agent on the operator's explicit instruction. The
operator builds the release archives locally from the tagged commit and
uploads them. Pushing the tag also starts the Release build workflow, which
builds and verifies the CLI and Agent Kits for current releases. The
published checksum comparison and provenance cover the CLI only. See
"The CI build and its provenance" below.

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

For new releases, put Go 1.27.5 on `PATH`. The committed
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

### Verify candidates locally before publication

Build all six CLI archives and all three kit archives from the same clean
candidate checkout. Use separate, empty directories for the two sets. For
an untagged preview, set `version=v0.0.0-preview`. For a release, use its tag.

```sh
candidate_dir="$(mktemp -d)"
export REPLAN_RELEASE_DIR="$candidate_dir/cli"
export REPLAN_AGENT_KIT_DIR="$candidate_dir/kits"
export REPLAN_AGENT_KIT_PURPOSE='work agreed with the owner'
REPLAN_RELEASE_VERSION="$version" scripts/build-release.sh
for target in linux/amd64 linux/arm64 windows/amd64; do
  REPLAN_AGENT_KIT_VERSION="$version" REPLAN_AGENT_KIT_TARGET="$target" \
    scripts/build-agent-kit.sh
done
scripts/verify-release.sh "$version" "$REPLAN_RELEASE_DIR" "$REPLAN_AGENT_KIT_DIR"
```

The verifier requires `SHA256SUMS` alongside the six CLI archives and a
`.sha256` sidecar alongside each of the three kit archives. It checks every
checksum and copies a single expected regular binary member into a private
temporary directory as a non-executable file. The CLI binary is directly
under the archive's top-level directory. The kit binary is under `bin/`
inside its top-level directory. The filename is `replan` or `replan.exe`
on Windows.

The verifier checks the embedded main path `github.com/kogriv/replan/cmd/replan`,
Go patch and target. It runs govulncheck v1.10.0 in binary mode and requires
protocol v1.0.0 at symbol scan level and exactly one `SBOM` JSON message
whose `go_version` matches the pinned Go patch. Scanner errors,
invalid output and findings fail verification. Archive binaries are never
executed by the verifier. It needs the pinned local Go toolchain and access
to the Go vulnerability database. Use these exact verified archive files for
publication.

### Compare Agent Kits

For revisions with the reproducible kit builder, use two independent
checkouts of the same commit, the same pinned Go, Python and zlib versions,
the same release version and the public purpose above. Use trusted, clean
build scripts. The builder reads packaged inputs from Git, not local edits.
Do not pass a private project name as the public purpose: the notice is
part of the archive. A different purpose intentionally changes the digest.

Run the build block above in each checkout with separate output directories.
Set `first` and `second` to the two absolute kit output directories:

```bash
set -euo pipefail
for suffix in linux-amd64.tar.gz linux-arm64.tar.gz windows-amd64.zip; do
  name="replan-agent-kit-$version-$suffix"
  for dir in "$first" "$second"; do
    (cd "$dir" && sha256sum --check "$name.sha256")
  done
  cmp "$first/$name" "$second/$name"
  cmp "$first/$name.sha256" "$second/$name.sha256"
done
```

Use Bash for the comparison. Expect exactly three archives and their three
sidecars. Stop on any difference. Compare the embedded binaries with the
matching CLI targets separately when changing the toolchain or packaging.
Do not regenerate an old published kit with a newer packager to make its
digest match. Keep the original bytes and record the packaging difference.

### Optional version and commit inspection

Only run these commands on a trusted binary you built locally for your
host. For a local Linux/amd64 candidate build:

```sh
inspect_dir="$(mktemp -d)"
tar -xzf "$REPLAN_RELEASE_DIR/replan_${version}_linux_amd64.tar.gz" -C "$inspect_dir"
local_binary="$inspect_dir/replan_${version}_linux_amd64/replan"
"$local_binary" version --format json
"$local_binary" --version
git rev-parse HEAD
```

Compare the reported version with `$version` and the JSON commit with the
candidate commit. The JSON also reports the build date, Go version, target
and RePlan project format version.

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

## Publish the GitHub release

### Prepare the complete download set locally

For releases with three kits, use the exact verified directories from
[candidate verification](#verify-candidates-locally-before-publication).
Use absolute paths and the final version label. Never put a combined kit
manifest in the verifier's input directory: the verifier requires exactly
three archives and their three sidecars there. Stage 11 files in a new
directory, outside both inputs. Do not upload the individual sidecars.

```bash
set -euo pipefail
assets=$(mktemp -d)
cp "$REPLAN_RELEASE_DIR/SHA256SUMS" "$assets/"
for os in linux darwin windows; do
  ext=tar.gz
  if [[ $os == windows ]]; then ext=zip; fi
  for arch in amd64 arm64; do
    name="replan_${version}_${os}_${arch}.$ext"
    cp "$REPLAN_RELEASE_DIR/$name" "$assets/"
  done
done
for suffix in linux-amd64.tar.gz linux-arm64.tar.gz windows-amd64.zip; do
  name="replan-agent-kit-$version-$suffix"
  cp "$REPLAN_AGENT_KIT_DIR/$name" "$assets/"
  cat "$REPLAN_AGENT_KIT_DIR/$name.sha256" >> "$assets/AGENT-KIT-SHA256SUMS"
done
(cd "$assets" && sha256sum --check --strict SHA256SUMS AGENT-KIT-SHA256SUMS)
```

### Tag and publication are separate decisions

Only push the reviewed tag on explicit approval. This exposes the tag and
starts Release build. It does not authorize creating a GitHub Release.
Wait for the run on the exact commit, check its CLI manifest against
`$assets/SHA256SUMS`, and review the provenance scope below. Stop on mismatch.

After separate publication approval, use the reviewed staging directory.
Check the repository, remote tag target and existing releases first. If a
draft or release exists, inspect it instead of creating another or replacing
its assets. For a new release:

```bash
set -euo pipefail
files=("${assets:?}"/*)
[[ ${#files[@]} == 11 ]]
(cd "$assets" && sha256sum --check --strict SHA256SUMS AGENT-KIT-SHA256SUMS)
gh release create "$version" "${files[@]}" --repo kogriv/replan \
  --draft --verify-tag --generate-notes --title "RePlan $version"
```

Review the draft, including compatibility notes and the separate plugin
rollout. Compare all names, sizes and digests before making it public.
After publication, download the assets into a fresh directory, compare
both manifests with the originals and verify all nine archive hashes.
Verify the CLI attestation; do not claim kit attestations.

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
toolchain and source tree. For a tag with a committed Go pin, Release build
also builds the three kit targets and verifies all nine candidate archives
before comparison and attestation. It loads the verifier from the workflow
revision, including when the selected tag has no verifier file. Vetted
historical tags without a pin use the original CLI checksum comparison.
The release workflow checks GitHub for a published release
and fails if the lookup fails or the published `SHA256SUMS` differs.
For an unpublished tag, compare the CI and local manifests before publishing:

```sh
gh run download --repo kogriv/replan --name release-archives --dir /tmp/ci-release <run id>
diff /tmp/ci-release/SHA256SUMS "$REPLAN_RELEASE_DIR/SHA256SUMS"
```

The workflow attests the six CLI archives and `SHA256SUMS` on a tag push.
When the checksums match, the attestation made in CI covers the
CLI archives uploaded from the local build. Anyone can then check a download:

```sh
gh attestation verify "replan_${version}_linux_amd64.tar.gz" --repo kogriv/replan
```

The kit directory is separate. The published-manifest comparison, retained
`release-archives` artifact and attestation subjects do **not** include kits.
Verifying candidate binaries or comparing local rebuilds does not attest
the published kit. Equivalent coverage would require a separate manifest
for the exact three kit names and hashes, comparison against the published
kit manifest, retention of the verified kit files, and attestation of those
files and their manifest. Gate this on the first release that adopts the
new contract; older releases must keep their historical comparison rules.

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
