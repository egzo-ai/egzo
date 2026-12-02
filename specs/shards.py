# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The shards the docker cell of specs.yml runs (#299): the spec files of each, and the image groups it downloads.

The docker cell is the required check of a pull request and the longest job of a run (about 36 minutes, 33 of them pytest
on CI), so it runs as four jobs on four fresh VMs at once, each running its files one after another. Separate VMs, never
xdist: see specs/README.md, "Serial". A small job named `specs (docker)` aggregates them and is the required check.

A shard downloads only the image groups of scripts/ci-images.sh that its specs use:

    egzo      the sidecar image (and the egzo binary under test); every shard
    hub       the hub image; the project and rest shards, so that a spec that brings the hub up finds it
    harness   the harness base image and the harness images, 1.8 GB: only the shards that run one
              (harness/*, browser/, agent/test_agent_docker.py)

The files are spread by what each one took on CI (the docker cell of the run before the shards, JUnit), so the four
end within a couple of minutes of each other:

    harness-ahp   ~7.0 min   the AHP harness specs, and the small areas
    harness-tui   ~9.8 min   the TUI and browser harness specs, and the proxy specs
    project       ~9.8 min   project/ and workspace/
    rest          ~8.9 min   agent/ (but test_agent_docker.py), message/, the top-level test_*.py

Rebalance them when a shard is consistently the last one of a run.

A shard's entry is a file, a glob of files, or a directory ("dir/") that claims every test file below it which no shard
names explicitly: a new spec file under agent/ or project/ joins its shard by itself. A file in no shard, or named by two,
fails test_meta.py, so it can never be skipped or run twice by accident.

    python specs/shards.py check          # what test_meta.py checks, by hand
    python specs/shards.py list rest      # the files of one shard, to run them locally
    python specs/shards.py matrix         # the shards as specs.yml's matrix sees them (JSON)
"""

import fnmatch
import json
import re
import sys
from pathlib import Path

SPECS = Path(__file__).resolve().parent

# The groups of scripts/ci-images.sh, in the order a shard downloads them.
GROUPS = {
    "harness-ahp": ["egzo", "harness"],
    "harness-tui": ["egzo", "harness"],
    "project": ["egzo", "hub"],
    "rest": ["egzo", "hub"],
}

# What each shard runs: a file, a glob, or a directory ("dir/") for the test files below it that are not named otherwise.
# harness/ holds two shards' worth of files, so each one is named; the areas that fit in one shard are a directory.
SHARDS = {
    "harness-ahp": [
        "harness/test_harness_ahp.py",
        "harness/test_harness_claude_ahp.py",
        "harness/test_harness_claude_sign_in.py",
        "agent/test_agent_docker.py",
        "session/",
        "service/",
        "system/",
    ],
    "harness-tui": [
        "harness/test_harness_happy_path.py",
        "harness/test_harness_integrations.py",
        "harness/test_harness_codex.py",
        "browser/",
        "proxy/",
    ],
    "project": [
        "project/",
        "workspace/",
    ],
    "rest": [
        "agent/",
        "message/",
        "test_*.py",
    ],
}

# Nothing of a shard's name or files goes through a shell unquoted: specs.yml puts them in a matrix, and the shard's files
# on pytest's command line.
NAME = re.compile(r"[a-z0-9]+(-[a-z0-9]+)*")
ENTRY = re.compile(r"[A-Za-z0-9_./*?\[\]-]+")
IGNORED = {".venv", "__pycache__", ".pytest_cache"}


def spec_files():
    """Every spec file: the test_*.py below specs/, but those of the virtualenv and the caches."""
    return sorted(
        path.relative_to(SPECS).as_posix()
        for path in SPECS.rglob("test_*.py")
        if not IGNORED & set(path.relative_to(SPECS).parts)
    )


def _named(entry, files):
    """The spec files an entry that is not a directory names: a glob, or the file itself."""
    if any(c in entry for c in "*?["):
        return [f for f in files if fnmatch.fnmatchcase(f, entry)]
    return [entry] if entry in files else []


def assignment():
    """({file: shard}, [what is wrong with that]): every spec file in exactly one shard.

    A file named by a shard (or by its glob) is that shard's, even when a directory entry of another shard is above it;
    a file only below directory entries is the shard of the one entry that claims it."""
    files = spec_files()
    problems = []
    named = {}
    for shard, entries in SHARDS.items():
        for entry in entries:
            if entry.endswith("/"):
                continue
            matched = _named(entry, files)
            if not matched:
                problems.append(f"{shard}: {entry} names no spec file")
            for path in matched:
                named.setdefault(path, []).append(shard)
    directories = {
        shard: [entry for entry in entries if entry.endswith("/")] for shard, entries in SHARDS.items()
    }
    assigned = {}
    for path in files:
        owners = sorted(set(named.get(path, ())))
        if owners:
            if len(owners) > 1:
                problems.append(f"{path} is named by several shards: {', '.join(owners)}")
                continue
            assigned[path] = owners[0]
            continue
        claims = sorted(shard for shard, entries in directories.items() if any(path.startswith(e) for e in entries))
        if len(claims) == 1:
            assigned[path] = claims[0]
        elif not claims:
            problems.append(f"{path} is in no shard: name it in specs/shards.py")
        else:
            problems.append(f"{path} is below the directories of several shards: {', '.join(claims)}")
    return assigned, problems


def problems():
    """Everything test_meta.py fails on: a file in no shard or in two, a shard name or group the workflow cannot use."""
    issues = []
    for shard, entries in SHARDS.items():
        if not NAME.fullmatch(shard):
            issues.append(f"{shard!r} is not a shard name (lowercase words joined by -)")
        if shard not in GROUPS:
            issues.append(f"{shard} has no image groups in GROUPS")
        for group in GROUPS.get(shard, ()):
            if group not in ("egzo", "hub", "harness"):
                issues.append(f"{shard}: {group!r} is not a group of scripts/ci-images.sh")
        if not entries:
            issues.append(f"{shard} runs nothing")
        for entry in entries:
            if not ENTRY.fullmatch(entry):
                issues.append(f"{shard}: {entry!r} is not a path this workflow can put on a command line")
            elif not entry.endswith("/") and not (SPECS / entry).parent.exists():
                issues.append(f"{shard}: {entry} is in a directory that does not exist")
    for group in GROUPS:
        if group not in SHARDS:
            issues.append(f"GROUPS names {group}, which is not a shard")
    _, assignment_problems = assignment()
    return issues + assignment_problems


def files(shard):
    """The spec files of one shard, in the order they run."""
    assigned, issues = assignment()
    if issues:
        raise SystemExit("\n".join(issues))
    if shard not in SHARDS:
        raise SystemExit(f"no shard {shard!r}: {', '.join(SHARDS)}")
    return [path for path in sorted(assigned) if assigned[path] == shard]


def matrix():
    """The shards as specs.yml's matrix includes them: the name, the files as one command line, the image groups."""
    assigned, issues = assignment()
    if issues:
        raise SystemExit("\n".join(issues))
    return [
        {
            "name": shard,
            "files": " ".join(path for path in sorted(assigned) if assigned[path] == shard),
            "groups": ",".join(GROUPS[shard]),
        }
        for shard in SHARDS
    ]


def main(argv):
    command = argv[1] if len(argv) > 1 else "check"
    if command == "check":
        issues = problems()
        print("\n".join(issues) if issues else f"{len(SHARDS)} shards, every spec file in exactly one")
        return 1 if issues else 0
    if command == "list" and len(argv) == 3:
        print(" ".join(files(argv[2])))
        return 0
    if command == "matrix" and len(argv) == 2:
        print(json.dumps(matrix(), separators=(",", ":")))
        return 0
    print("usage: shards.py [check | list <shard> | matrix]", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
