# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The per-area status table of the spec status model (spec_status.py), over one run or over the shards of the docker cell.

A run prints the table at its end. The four shards of the docker cell each print their own, and the aggregator job prints
the table of the whole cell over the `--spec-json` of every shard:

    python specs/spec_table.py specs-shard-*.json

No pytest here: the aggregator runs it with the runner's python3, outside the specs' virtualenv.
"""

import json
import sys

COLUMNS = ["done", "broken", "unsupported", "skipped"]


def area(nodeid):
    stem = nodeid.split("::")[0].rsplit("/", 1)[-1].removesuffix(".py")
    return stem.removeprefix("test_")


def table(status):
    """The lines of the table: one row per area (one per test_<area>.py), the total, and the share that is done."""
    areas = {}
    for nodeid, outcome in status.items():
        areas.setdefault(area(nodeid), dict.fromkeys(COLUMNS, 0))[outcome] += 1
    width = max((len(name) for name in areas), default=len("area")) + 2
    lines = ["area".ljust(width) + "".join(c.rjust(13) for c in COLUMNS)]
    totals = dict.fromkeys(COLUMNS, 0)
    for name in sorted(areas):
        lines.append(name.ljust(width) + "".join(str(areas[name][c]).rjust(13) for c in COLUMNS))
        for c in COLUMNS:
            totals[c] += areas[name][c]
    lines.append("total".ljust(width) + "".join(str(totals[c]).rjust(13) for c in COLUMNS))
    lines.append(f"{totals['done']}/{sum(totals.values())} specs done")
    return lines


def merge(paths):
    """The status of every spec over several runs. A spec is in one shard, so a nodeid in two is a shard mistake."""
    status = {}
    for path in paths:
        with open(path) as stream:
            shard = json.load(stream)
        for nodeid, outcome in shard.items():
            if nodeid in status:
                raise SystemExit(f"{nodeid} is in two runs: the shards overlap (at {path})")
            status[nodeid] = outcome
    return status


if __name__ == "__main__":
    if len(sys.argv) < 2:
        raise SystemExit("usage: spec_table.py <spec json>...")
    print("\n".join(table(merge(sys.argv[1:]))))
