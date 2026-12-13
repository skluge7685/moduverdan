"""Fails when Go statement coverage is below the required thresholds.

Usage: check_coverage.py PROFILE --total 85 [--group A.go,B.go=90 ...]

Coverage is statement-weighted over the profile. Groups aggregate the named
source files (matched by base name) and are checked as a single unit.
"""
import argparse
import collections
import re
import sys

LINE = re.compile(r"^(?P<file>.+?):\d+\.\d+,\d+\.\d+ (?P<statements>\d+) (?P<count>\d+)$")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("profile")
    parser.add_argument("--total", type=float, required=True)
    parser.add_argument("--group", action="append", default=[], metavar="FILES=PERCENT")
    args = parser.parse_args()

    files = collections.defaultdict(lambda: [0, 0])
    with open(args.profile, encoding="utf-8") as profile:
        for raw in profile.read().splitlines()[1:]:
            match = LINE.match(raw)
            if not match:
                raise SystemExit(f"unrecognised coverage line: {raw!r}")
            name = match["file"].rsplit("/", 1)[-1]
            statements = int(match["statements"])
            files[name][0] += statements
            if int(match["count"]) > 0:
                files[name][1] += statements

    def percent(entry):
        return 100.0 * entry[1] / entry[0] if entry[0] else 100.0

    failures = []
    total = [sum(v[0] for v in files.values()), sum(v[1] for v in files.values())]
    print(f"total: {percent(total):.1f}% (required {args.total:g}%)")
    if percent(total) < args.total:
        failures.append(f"total coverage {percent(total):.1f}% < {args.total:g}%")

    for requirement in args.group:
        names, _, threshold = requirement.rpartition("=")
        members = names.split(",")
        missing = [name for name in members if name not in files]
        if missing:
            failures.append(f"{', '.join(missing)} not present in the coverage profile")
            continue
        value = percent([sum(files[n][0] for n in members), sum(files[n][1] for n in members)])
        print(f"{names}: {value:.1f}% (required {float(threshold):g}%)")
        if value < float(threshold):
            failures.append(f"{names} coverage {value:.1f}% < {float(threshold):g}%")

    for failure in failures:
        print(f"FAIL: {failure}", file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
