"""Check q0's range output on this checkout. No application logs are needed."""

import argparse
from pathlib import Path
import re
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
RANGES = ("1:30", "21:40", "1:30")


def read(exe, state, name, span, replay):
    args = [exe, "-root", str(ROOT), "-state", str(state), "-session", "sample"]
    if replay:
        args.append("-again")
    result = subprocess.run(
        [*args, "-r", span, name], stdout=subprocess.PIPE, check=True, timeout=60
    )
    text = result.stdout.decode("utf-8").strip()
    if text.startswith("truncated\n"):
        raise ValueError(f"{name} {span} was truncated")
    return text


def check(name, span, reference, actual, delivered):
    """Check both the text that arrived and every omitted line number."""
    rows = {} if reference == "no rows" else {
        int(row.split(":", 1)[0]): row for row in reference.split("\n")
    }
    if not rows:
        if actual != "no rows":
            raise ValueError(f"{name} {span} should be empty")
        return
    shown = actual.split("\n")
    omitted = set()
    if shown[0].startswith("seen "):
        for part in shown.pop(0)[5:].split(","):
            match = re.fullmatch(r"(\d+)(?:-(\d+))?", part)
            if not match:
                raise ValueError(f"Unexpected marker in {name}")
            start = int(match[1])
            end = int(match[2] or start)
            omitted.update(range(start, end + 1))
    expected = [row for n, row in rows.items() if n not in delivered]
    if shown != expected or omitted != delivered.intersection(rows):
        raise ValueError(f"Unexpected output for {name} {span}")
    delivered.update(rows)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--q0", default="q0", help="q0 2.1+ executable")
    parser.add_argument("--tokens", action="store_true", help="use tiktoken o200k_base")
    options = parser.parse_args()
    if options.tokens:
        import tiktoken

        encoding = tiktoken.get_encoding("o200k_base")

        def count(text):
            return len(encoding.encode_ordinary(text))
    else:
        def count(text):
            return len(text.encode("utf-8"))

    paths = sorted(p for p in ROOT.glob("*.go") if not p.name.endswith("_test.go"))
    if not paths:
        parser.error("Run this example from a source checkout containing Go files")
    totals = [[0, 0] for _ in RANGES]
    with tempfile.TemporaryDirectory(dir=ROOT, prefix=".q0-check-") as temp:
        for path in paths:
            delivered = set()
            for span, pair in zip(RANGES, totals):
                before = read(options.q0, Path(temp) / "replay", path.name, span, True)
                after = read(options.q0, Path(temp) / "tracked", path.name, span, False)
                check(path.name, span, before, after, delivered)
                pair[0] += count(before)
                pair[1] += count(after)

    unit = "o200k_base tokens" if options.tokens else "UTF-8 bytes"
    print(f"{len(paths)} files, {unit} in trimmed CLI replies")
    print(f"{'Range':<10}{'Replay':>10}{'Tracked':>10}{'Saved':>10}")
    combined = [sum(pair[i] for pair in totals) for i in (0, 1)]
    for span, (before, after) in zip((*RANGES, "Total"), [*totals, combined]):
        print(f"{span:<10}{before:>10}{after:>10}{1 - after / before:>9.1%}")


if __name__ == "__main__":
    main()
