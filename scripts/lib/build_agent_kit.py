"""Build the agent kit from one committed tree, independent of checkout state."""

import io
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path, PurePosixPath

import release_go
from release_artifacts import build_command, checksum, write_tar, write_zip


ROOT = Path(__file__).resolve().parents[2]
SAMPLE = """
.replan/policy.yaml
.replan/project.yaml
actuals/actuals.2026-W28.yaml
audit/audit.2026-07.jsonl
baselines/baseline.2026-07-06.initial.yaml
canonical/actors.yaml
canonical/availability.yaml
canonical/capacities.yaml
canonical/current_plan.yaml
canonical/deadlines.yaml
canonical/dependencies.yaml
canonical/resource_demands.yaml
canonical/resource_pools.yaml
canonical/resources.yaml
canonical/tasks.yaml
evidence/evidence.2026-W28.yaml
evidence/files/.gitkeep
proposals/accepted/.gitkeep
proposals/open/proposal.adjust-remaining-task-op-1234.20260706.yaml
proposals/rejected/.gitkeep
proposals/superseded/.gitkeep
reports/weekly/.gitkeep
scenarios/scenario.ivan-capacity-6.yaml
scenarios/scenario.ivan-unavailable-week-28.yaml
scenarios/scenario.openai-quota-300k.yaml
scenarios/scenario.task-op-1234-planned-10.yaml
scenarios/scenario.task-op-1234-reassign-petr.yaml
scenarios/scenario.task-op-1234-remaining-5.yaml
""".split()


def git(*args, **kwargs):
    return subprocess.check_output(("git", "--no-replace-objects", *args), cwd=ROOT, **kwargs)


def snapshot(commit, root, inputs):
    # Read raw blobs. Even git archive can substitute or omit files via
    # export-subst/export-ignore in the local repository's info/attributes.
    tree = git("ls-tree", "-rz", commit, "--", "cmd", "internal", "go.mod", "go.sum",
               release_go.PIN, *inputs)
    blobs = {}
    for entry in tree.split(b"\0")[:-1]:
        header, name = entry.split(b"\t", 1)
        mode, _, oid = header.split()
        path = Path(os.fsdecode(name))
        if mode not in (b"100644", b"100755") or path.anchor or ".." in path.parts:
            raise ValueError(f"expected regular source file: {path}")
        blobs[path] = oid
    for required in ("go.mod", release_go.PIN, *inputs):
        if Path(required) not in blobs:
            raise ValueError(f"missing committed input: {required}")
    data = io.BytesIO(git("cat-file", "--batch", input=b"\n".join(blobs.values()) + b"\n"))
    for path, oid in blobs.items():
        actual, kind, size = data.readline().split()
        if actual != oid or kind != b"blob":
            raise ValueError(f"missing blob for {path}")
        destination = root / path
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_bytes(data.read(int(size)))
        if data.read(1) != b"\n":
            raise ValueError(f"incomplete blob for {path}")


def archive_members(top, paths, executables):
    members = {}
    for name, path in paths.items():
        member = PurePosixPath(top, name)
        for parent in member.parents:
            if parent.parts:
                members[str(parent)] = (None, 0o755)
        members[str(member)] = (path, 0o755 if name in executables else 0o644)
    return [(path, name, mode) for name, (path, mode) in sorted(members.items())]


def build(output, target, scripts, libs):
    if git("rev-parse", "--show-prefix").strip():
        raise ValueError("the agent kit must be built from a Git repository root")
    commit, date, epoch = git("log", "-1", "--no-show-signature", "--format=%H %cI %ct", "HEAD",
                              text=True).split()
    version = os.getenv("REPLAN_AGENT_KIT_VERSION") or date[:10].replace("-", "") + "-" + commit[:7]
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._+-]*", version):
        raise ValueError("invalid REPLAN_AGENT_KIT_VERSION")
    purpose = os.getenv("REPLAN_AGENT_KIT_PURPOSE") or "work agreed with the owner"
    goos, goarch = target.split("/")
    windows = goos == "windows"
    top = f"replan-agent-kit-{version}-{goos}-{goarch}"
    binary = "replan.exe" if windows else "replan"
    docs = ["README.md", "env.local.example", ".gitattributes", "NOTICE.md"]
    if windows:
        docs.append("WINDOWS.md")
    executables = {f"scripts/{name}" for name in scripts.split()}
    unchanged = executables | {"LICENSE"}
    unchanged.update(f"scripts/lib/{name}" for name in libs.split())
    unchanged.update(f"examples/small-team/{name}" for name in SAMPLE)
    files = {name: name for name in unchanged}
    files.update({name: f"docs/agent-kit/{name}" for name in docs})

    with tempfile.TemporaryDirectory(prefix="replan-agent-kit.", dir=os.getenv("TMPDIR") or None) as tmp:
        root = Path(tmp).resolve()
        source = root / "source"
        snapshot(commit, source, files.values())
        os.environ.update(GOWORK="off", GOFLAGS="", GOENV="off")
        env = release_go.checked_go(release_go.parse_pin((source / release_go.PIN).read_text()))
        env.update(CGO_ENABLED="0", GOOS=goos, GOARCH=goarch)
        subprocess.run(build_command(version, commit, date, root / binary), cwd=source, env=env, check=True)

        paths = {name: source / path for name, path in files.items()}
        paths["VERSION"] = root / "VERSION"
        paths["VERSION"].write_bytes((version + "\n").encode())
        notice = paths["NOTICE.md"].read_bytes().replace(b"@PURPOSE@", purpose.encode())
        paths["NOTICE.md"] = root / "NOTICE.md"
        paths["NOTICE.md"].write_bytes(notice)
        paths[f"bin/{binary}"] = root / binary
        executables.add(f"bin/{binary}")

        output.mkdir(parents=True, exist_ok=True)
        archive = output / (top + (".zip" if windows else ".tar.gz"))
        writer = write_zip if windows else write_tar
        writer(archive, archive_members(top, paths, executables), int(epoch))
        Path(f"{archive}.sha256").write_bytes(f"{checksum(archive)}  {archive.name}\n".encode())
        print(archive.as_posix())


if __name__ == "__main__":
    try:
        build(Path(sys.argv[1]), *sys.argv[2:])
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"build-agent-kit: {error}")
