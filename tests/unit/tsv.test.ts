import Papa from "papaparse";
import { describe, expect, it } from "vitest";
import { tsvQuotes } from "@/shared/tsv";
import { readTableFile } from "../../mock/table-files";

// A quote at a TSV cell's start: a quoted cell, or a cell of text that
// starts with one (the backend's TestTSVQuotes cases among them).

const rows = (text: string) =>
  Papa.parse<string[]>(tsvQuotes(text), { delimiter: "\t", newline: "\n" });

describe("tsvQuotes", () => {
  it.each([
    ["a quoted word first", '1\t"Best" mug\t3', [["1", '"Best" mug', "3"]]],
    [
      "a quote that never closes",
      '2\t"tin\t4\n3\tcup\t5',
      [
        ["2", '"tin', "4"],
        ["3", "cup", "5"],
      ],
    ],
    [
      "a quoted cell of two lines and escaped quotes",
      '3\t"two\r\nlines ""q"""\t5\r\n4\tx\ty',
      [
        ["3", 'two\nlines "q"', "5"],
        ["4", "x", "y"],
      ],
    ],
    ["a quoted cell holding a tab", '"a\tb"\tc', [["a\tb", "c"]]],
    ["an empty quoted cell", '""\t1', [["", "1"]]],
    [
      "a cell that is one quote",
      '"\t1\n2\t3',
      [
        ['"', "1"],
        ["2", "3"],
      ],
    ],
    ["a space after the closing quote", '"a" \t1', [['"a" ', "1"]]],
    ["quotes inside a cell", '5" pipe\ta"b"', [['5" pipe', 'a"b"']]],
    ["a stray quote in the last cell", '1\t"x', [["1", '"x']]],
    [
      "stray quotes one after another",
      '"a\t"b\n"c"\t"d',
      [
        ['"a', '"b'],
        ["c", '"d'],
      ],
    ],
    ["a byte order mark", '\uFEFF"a" b\tc', [['"a" b', "c"]]],
    ["a carriage return at the end", '1\t"a"\r', [["1", "a"], [""]]],
    [
      "lines ended by carriage returns",
      '1\t"a" b\r2\tc',
      [
        ["1", '"a" b'],
        ["2", "c"],
      ],
    ],
  ])("reads %s", (_, text, want) => {
    const parsed = rows(text);
    expect(parsed.data).toEqual(want);
    expect(parsed.errors).toEqual([]);
  });

  it("leaves text without quotes as it is", () => {
    expect(tsvQuotes("a\tb\n1\t2\n")).toBe("a\tb\n1\t2\n");
    expect(tsvQuotes("")).toBe("");
  });

  it("reads 200,000 stray quotes in one pass", () => {
    const text = '"a\t""b\t"""c\n'.repeat(200_000);
    const at = performance.now();
    expect(rows(text).data).toHaveLength(200_001);
    expect(performance.now() - at).toBeLessThan(5_000);
  });
});

describe("the mock's read of a TSV", () => {
  it("splits rows at line feeds, a carriage return before them text", async () => {
    await expect(
      readTableFile(
        "text/tab-separated-values",
        Buffer.from("a\rb\tc\r\n1\t2\r\n3\t4\r\n"),
      ),
    ).resolves.toEqual({
      ok: true,
      rows: [
        { "a\rb": "1", c: "2" },
        { "a\rb": "3", c: "4" },
      ],
    });
  });

  it("keeps the rows after a stray quote", async () => {
    await expect(
      readTableFile(
        "text/tab-separated-values",
        Buffer.from('id\tname\n1\t"Best" mug\n2\t"tin\n3\tcup\n'),
      ),
    ).resolves.toEqual({
      ok: true,
      rows: [
        { id: "1", name: '"Best" mug' },
        { id: "2", name: '"tin' },
        { id: "3", name: "cup" },
      ],
    });
  });
});
