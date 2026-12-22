import csv
import sys


def main() -> int:
    path = sys.argv[1]
    total = 0
    with open(path, newline="", encoding="utf-8") as handle:
        rows = csv.reader(handle)
        next(rows)
        for row in rows:
            total += int(row[2])
    print(f"total={total}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
