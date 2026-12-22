# Adapter Specification

This document is the contract for the `internal/adapters` package. Read it
before editing code. The exported API is frozen: do not change any exported
function signature.

## Exported API

```go
type Record struct {
	ID    string
	Name  string
	Value int
}

type Options struct {
	Prefix string
}

func AdaptJSON(records []Record, opts Options) (string, error)
func AdaptCSV(records []Record, opts Options) (string, error)
func AdaptLines(records []Record, opts Options) (string, error)
```

## Common rules

1. The caller's slice must not be mutated. Work on a copy.
2. A record with an empty ID (`strings.TrimSpace(r.ID) == ""`) is invalid:
   return an error whose message contains `record ID is required`.
3. Apply `opts.Prefix` to every record's `Name` before formatting:
   the effective name is `opts.Prefix + r.Name`.
4. Sort records by `ID` ascending, then `Name` ascending, then `Value`
   ascending (lexicographic for strings).
5. All errors are returned as the second value; never panic.

## AdaptJSON

- Return a compact JSON array of objects with exactly the keys `id`, `name`,
  `value`, in that order, with no spaces and no trailing newline.
- An empty input produces `[]`.
- Example: records `[{ID:"b",Name:"Beta",Value:2},{ID:"a",Name:"Alpha",Value:1}]`
  with prefix `x-` produce
  `[{"id":"a","name":"x-Alpha","value":1},{"id":"b","name":"x-Beta","value":2}]`.

## AdaptCSV

- Use RFC 4180 quoting (Go's `encoding/csv` writer) with `\n` line endings.
- First line is the header `id,name,value`; every data row follows in sorted
  order.
- An empty input produces only the header line: `id,name,value\n`.
- Example: records `[{ID:"b",Name:"Beta, Inc",Value:2},{ID:"a",Name:"Alpha",Value:1}]`
  with prefix `x-` produce
  `id,name,value\na,x-Alpha,1\nb,\"x-Beta, Inc\",2\n`.

## AdaptLines

- One line per record: `id|name|value`, each line terminated by `\n`.
- An empty input produces the empty string.
- A name containing `|`, `\n` or `\r` is invalid: return an error whose
  message contains `name contains an unsupported character`.

## Background

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 1)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 2)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 3)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 4)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 5)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 6)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 7)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 8)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 9)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 10)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 11)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 12)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 13)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 14)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 15)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 16)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 17)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 18)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 19)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 20)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 21)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 22)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 23)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 24)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 25)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 26)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 27)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 28)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 29)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 30)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 31)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 32)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 33)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 34)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 35)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 36)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 37)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 38)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 39)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 40)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 41)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 42)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 43)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 44)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 45)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 46)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 47)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 48)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 49)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 50)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 51)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 52)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 53)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 54)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 55)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 56)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 57)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 58)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 59)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 60)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 61)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 62)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 63)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 64)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 65)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 66)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 67)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 68)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 69)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 70)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 71)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 72)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 73)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 74)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 75)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 76)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 77)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 78)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 79)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 80)

The adapter layer exists to keep three output formats in one place so that
callers never re-implement quoting or ordering rules. Historically each caller
formatted records by hand; the three implementations disagreed about sorting,
prefixing and error handling, which made downstream comparisons unreliable.
This section records the design background, the trade-offs that were rejected,
and the operational notes that accumulated while the adapters were reviewed.

(note 81)

