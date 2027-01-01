import { useMemo } from "react";
import Papa from "papaparse";
import { tsvQuotes } from "@/shared/tsv";
import { delimitedPreview, type TableSource } from "./model";
import { PreviewGrid } from "./table-preview";

// A CSV or TSV document, split by papaparse (quotes, escaped quotes and
// line breaks in quoted fields; a TSV's cell that only starts with a quote is
// text) and shown as a table. Loaded on its own, when one is shown.

export function Delimited({
  text,
  source,
}: {
  text: string;
  source: TableSource;
}) {
  const preview = useMemo(() => {
    const parsed = Papa.parse<string[]>(
      source === "tsv" ? tsvQuotes(text) : text,
      {
        delimiter: source === "tsv" ? "\t" : ",",
        newline: source === "tsv" ? "\n" : undefined,
        skipEmptyLines: "greedy",
      },
    );
    return delimitedPreview(
      parsed.data,
      parsed.errors.flatMap((e) => (e.row === undefined ? [] : [e.row])),
    );
  }, [text, source]);
  return <PreviewGrid preview={preview} source={source} />;
}
