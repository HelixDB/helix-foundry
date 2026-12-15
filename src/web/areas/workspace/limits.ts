import type { FoundryLimits, FoundryUsage } from "../../../shared/wfe";
import { formatNumber } from "../../kit/util";
import { formatBytes } from "../data/model";
import { formatUsd } from "../documents/model";
import { TASKS } from "./usage";

// Settings › Limits' rows, pure (in test:coverage): the workspace's monthly
// caps (FoundryUsage's tasks) and the fixed limits every workspace has
// (FoundryLimits), both from the backend's GetFoundryUsage, which reads
// each where the check that enforces it does. Nothing here holds a limit
// of its own.

/** One limit: what it bounds, its value and, maybe, more in words. */
export type LimitRow = { label: string; value: string; hint?: string };

/** A group of limits under its heading. */
export type LimitGroup = {
  label: "Spending" | "Documents" | "Data" | "Ontologies" | "Analyst";
  rows: LimitRow[];
};

const PLACEHOLDER = "—";

/**
 * Settings › Limits' groups, in order: Spending (each capped task's monthly
 * cap, then one load's, one question's and one restricted member's month
 * of questions), Documents, Data, Ontologies and Analyst. Until the limits
 * are read every value is a dash, so the page keeps its shape; a field the
 * WFE leaves out is zero (grpc-gateway drops defaults), and a draft's
 * tables at zero have no limit. A capped task the WFE doesn't send has no
 * row.
 *
 * @example
 * limitGroups({ loadMaxUsdMicros: "20000000", questionsPerHour: 30 }, undefined)
 *   .find((g) => g.label === "Analyst")?.rows[0];
 * // { label: "Questions asked an hour", value: "30", hint: "Across the workspace" }
 */
export function limitGroups(
  limits: FoundryLimits | undefined,
  usage: FoundryUsage | undefined,
): LimitGroup[] {
  const l = limits,
    usd = (v: string | undefined) => (l ? formatUsd(v) : PLACEHOLDER),
    bytes = (v: string | undefined) => (l ? formatBytes(v) : PLACEHOLDER),
    count = (v: number | string | undefined) =>
      l ? formatNumber(v ?? 0) : PLACEHOLDER;
  const caps = TASKS.flatMap((t): LimitRow[] => {
    const cap = usage?.tasks?.find((e) => e.task === t.task)?.capUsdMicros;
    if (!usage) return [{ label: `${t.label} each month`, value: PLACEHOLDER }];
    return cap == null
      ? []
      : [
          {
            label: `${t.label} each month`,
            value: formatUsd(cap),
            hint: t.within ? "Part of Loads’ cap" : t.hint,
          },
        ];
  });
  return [
    {
      label: "Spending",
      rows: [
        ...caps,
        {
          label: "One load",
          value: usd(l?.loadMaxUsdMicros),
          hint: "A load or extract stops once it has spent this",
        },
        { label: "One question", value: usd(l?.questionMaxUsdMicros) },
        {
          label: "A restricted member’s questions each month",
          value: usd(l?.granteeQuestionsMonthlyUsdMicros),
          hint: "Within the workspace’s cap",
        },
      ],
    },
    {
      label: "Documents",
      rows: [
        {
          label: "Uploaded documents",
          value: count(l?.uploadedDocuments),
          hint: "A connection’s documents don’t count",
        },
        {
          label: "Document sets",
          value: count(l?.documentSets),
          hint: "A draft reads at most this many",
        },
        {
          label: "A text document",
          value: bytes(l?.textDocumentMaxBytes),
          hint: "Markdown, MDX or plain text",
        },
        {
          label: "A table file",
          value: bytes(l?.tableDocumentMaxBytes),
          hint: "CSV, TSV, JSON, JSON Lines or Parquet",
        },
        {
          label: "A PDF",
          value: bytes(l?.pdfDocumentMaxBytes),
          hint: l
            ? `At most ${formatNumber(l.pdfMaxPages ?? 0)} pages: a longer one isn’t read`
            : undefined,
        },
        {
          label: "Documents a connection keeps per set",
          value: count(l?.connectorSetDocuments),
          hint: "The newest at the source",
        },
      ],
    },
    {
      label: "Data",
      rows: [
        {
          label: "Rows in a synced table",
          value: count(l?.syncedTableMaxRows),
        },
        {
          label: "A synced table",
          value: bytes(l?.syncedTableMaxBytes),
          hint: "Uncompressed",
        },
        {
          label: "Syncs running at once",
          value: count(l?.syncsRunning),
          hint: "API sources’ syncs count apart",
        },
        { label: "API sources", value: count(l?.apiSources) },
        {
          label: "Send tokens per API source",
          value: count(l?.apiSourceTokens),
        },
      ],
    },
    {
      label: "Ontologies",
      rows: [
        {
          label: "Tables a draft reads",
          value: !l
            ? PLACEHOLDER
            : l.generationTables
              ? formatNumber(l.generationTables)
              : "No limit",
          hint: "Synced tables and table files",
        },
        {
          label: "Drafts started an hour",
          value: count(l?.generationsPerHour),
        },
        {
          label: "Loads kept per ontology",
          value: count(l?.loadsKept),
          hint: "The current one included",
        },
      ],
    },
    {
      label: "Analyst",
      rows: [
        {
          label: "Questions asked an hour",
          value: count(l?.questionsPerHour),
          hint: "Across the workspace",
        },
        {
          label: "Questions running at once",
          value: count(l?.questionsRunning),
          hint: "More wait their turn",
        },
        {
          label: "A restricted member’s questions an hour",
          value: count(l?.granteeQuestionsPerHour),
        },
      ],
    },
  ];
}
