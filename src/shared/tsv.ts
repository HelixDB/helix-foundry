// Quotes in tab-separated text, read as the backend's filesource package
// reads them (csv.go, tsvQuotes): spreadsheets quote a TSV's cells as a
// CSV's, other tools write a quote as it is, so a quote at a cell's start
// may be either.

/**
 * Tab-separated text with every cell that only starts with a quote written
 * as a quoted one, so a CSV reader given "\t" and "\n" reads it as text
 * instead of taking the rows after it into the cell. A quote opens a quoted
 * cell only when the first lone quote after it (a doubled one is an escaped
 * quote) ends the cell. Line endings become "\n".
 *
 * @example
 * tsvQuotes('1\t"Best" mug\r\n2\t"a\tb"'); // '1\t"""Best"" mug"\n2\t"a\tb"'
 */
export function tsvQuotes(tsv: string): string {
  const text = tsv
    .replace(/^\uFEFF/, "")
    .replace(tsv.includes("\n") ? /\r\n|\r$/g : /\r/g, "\n");
  // A loop over indexes, not a regex for a whole quoted cell: a cell may be
  // megabytes, and each character is passed over at most twice.
  const quoted = /(?:^|[\t\n])"/g;
  let out = "",
    copied = 0;
  while (quoted.test(text)) {
    const open = quoted.lastIndex - 1;
    let close = text.indexOf('"', open + 1);
    while (close >= 0 && text[close + 1] === '"')
      close = text.indexOf('"', close + 2);
    if (close >= 0 && /^[\t\n]?$/.test(text.charAt(close + 1))) {
      quoted.lastIndex = close + 1;
      continue;
    }
    const [cell] = /^[^\t\n]*/.exec(text.slice(open))!;
    out += `${text.slice(copied, open)}"${cell.replaceAll('"', '""')}"`;
    copied = quoted.lastIndex = open + cell.length;
  }
  return out + text.slice(copied);
}
