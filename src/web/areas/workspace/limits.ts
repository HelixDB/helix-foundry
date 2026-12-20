import type {
  Connector,
  FoundryDocument,
  FoundryDocumentSet,
  FoundryLimits,
  FoundryUsage,
} from "../../../shared/wfe";
import { formatNumber } from "../../kit/util";
import { formatBytes, isEventSource } from "../data/model";
import { formatUsd } from "../documents/model";
import { TASKS, USAGE_WARNING, capBars, usageView, type Level } from "./usage";

// What a task's reservation holds money for.
const heldFor = (task: string) =>
  TASKS.find((t) => t.task === task)?.heldFor ?? "work running";

// Settings › Limits' content, pure (in test:coverage): one table of rows,
// each a limit's name, what is used of it when something counts against
// it, and the limit. This month's spend against each monthly cap
// (FoundryUsage's tasks) comes first; then the fixed limits every
// workspace has (FoundryLimits), in sections, where the ones that count
// something the workspace holds (its uploaded documents, its own document
// sets and its API sources) carry their use too. Both come from the
// backend's GetFoundryUsage, which reads each where the check that
// enforces it does. Nothing here holds a limit of its own. Every row keeps
// its key (a FoundryUsageTask, or a FoundryLimits field), so a limit a
// workspace may change one day is found by it.

/** What a value shows until it is read. */
export const PLACEHOLDER = "—";

/**
 * What is used of a limit. `fill` is the share used, 0 to 1, and `held`
 * the share running work holds back on top of it (a cap's questions);
 * together never past 1. `said` puts it all in words for the bar's value
 * text, status included ("12% used", "Limit reached"), so the bar's colour
 * is never alone.
 */
export type LimitUse = {
  // "$12.40", "37", a dash until it is read, or why it couldn't be.
  used: string;
  fill: number;
  held: number;
  level: Level;
  // What running questions hold back, in words, when they hold anything.
  note?: string;
  said: string;
};

/** A limit's row: what it bounds, maybe more in words, its use, the limit. */
export type LimitRow = {
  key: keyof FoundryLimits | (typeof TASKS)[number]["task"];
  label: string;
  hint?: string;
  // "$100.00", "200", "No limit", or a dash until it is read.
  limit: string;
  use?: LimitUse;
};

/** The fixed limits' sections, in order. */
export type LimitSectionLabel =
  | "Each load and question"
  | "Documents"
  | "Synced data"
  | "Ontologies"
  | "Analyst";

/** A section of fixed limits and the fullest of its uses. */
export type LimitSection = {
  label: LimitSectionLabel;
  rows: LimitRow[];
  level: Level;
};

/** Settings › Limits: when the caps reset, this month's caps, the rest. */
export type LimitsView = {
  // "January 1", or empty until the month is read.
  resets: string;
  month: LimitRow[];
  sections: LimitSection[];
};

/**
 * What the workspace holds of what its limits count: unset until read,
 * null when it couldn't be.
 */
export type HeldCounts = {
  uploadedDocuments?: number | null;
  documentSets?: number | null;
  apiSources?: number | null;
};

/**
 * How long an upload waiting for its bytes still counts against the
 * workspace's documents: the backend's `documents.upload_ttl`, its
 * presigned PUT's life (15 minutes). An older one was abandoned.
 */
export const UPLOAD_COUNTS_MS = 15 * 60_000;

/**
 * What the workspace holds against its limits, as the backend counts each
 * where it checks it: its uploads (a connection's documents aren't, and
 * the workspace's documents list holds uploads only) that are uploaded or
 * still waiting for their bytes within UPLOAD_COUNTS_MS; the document sets
 * people made; and its API sources (connectors of kind events). Each list
 * is unset until it is read and null when it couldn't be, and its count
 * is too.
 *
 * @example
 * heldCounts(
 *   [{ id: "d1", status: "uploaded" }, { id: "d2", status: "pending_upload", createdAt: "2026-12-16T11:50:00Z" }],
 *   [{ id: "s1" }, { id: "s2", connector: { connectorId: "c1" } }],
 *   null,
 *   new Date("2026-12-16T12:00:00Z"),
 * );
 * // { uploadedDocuments: 2, documentSets: 1, apiSources: null }
 */
export function heldCounts(
  documents: readonly FoundryDocument[] | null | undefined,
  sets: readonly FoundryDocumentSet[] | null | undefined,
  connectors: readonly Connector[] | null | undefined,
  now: Date = new Date(),
): HeldCounts {
  const since = now.getTime() - UPLOAD_COUNTS_MS;
  return {
    uploadedDocuments:
      documents &&
      documents.filter(
        (d) =>
          d.status === "uploaded" ||
          (d.status === "pending_upload" &&
            Date.parse(d.createdAt || "") >= since),
      ).length,
    documentSets: sets && sets.filter((s) => !s.connector).length,
    // Clay sources count toward the API sources' cap, as the backend counts
    // every event source.
    apiSources:
      connectors && connectors.filter((c) => isEventSource(c.kind)).length,
  };
}

/**
 * A count's use of its limit: none until the limit is read (the row's
 * limit is a dash then); a dash while the count isn't read, and "Couldn’t
 * count" when it couldn't be. A limit of zero has no room at all, so
 * anything counted fills it.
 */
function countUse(
  max: number | undefined,
  count: number | null | undefined,
): LimitUse | undefined {
  if (max === undefined) return undefined;
  const limit = formatNumber(max);
  if (count == null)
    return {
      used: count === null ? "Couldn’t count" : PLACEHOLDER,
      fill: 0,
      held: 0,
      level: "room",
      said:
        count === null
          ? `Up to ${limit}; how many there are couldn’t be read`
          : `Up to ${limit}; counting`,
    };
  const fill = max > 0 ? Math.min(1, count / max) : 1,
    status = fill >= 1 ? "Limit reached" : `${Math.round(fill * 100)}% used`;
  return {
    used: formatNumber(count),
    fill,
    held: 0,
    level: fill >= 1 ? "full" : fill >= USAGE_WARNING ? "warn" : "room",
    said: `${formatNumber(count)} of ${limit}, ${status}`,
  };
}

/** The fullest level among rows' uses: room when none has one. */
const fullest = (rows: LimitRow[]): Level =>
  rows.some((r) => r.use?.level === "full")
    ? "full"
    : rows.some((r) => r.use?.level === "warn")
      ? "warn"
      : "room";

/**
 * Settings › Limits of the usage answer and what the workspace holds.
 *
 * - `month`: each capped task's spend this month against its cap, in
 *   Usage's order (capBars), API sources' saying it is part of Loads'.
 *   Until the month is read every task shows dashes and an empty bar, so
 *   the page keeps its shape; a task the WFE doesn't send, or without a
 *   cap, has no row.
 * - `sections`: the fixed limits, in order: Each load and question,
 *   Documents, Synced data, Ontologies and Analyst, with uploaded
 *   documents and document sets (Documents) and API sources (Synced data)
 *   against what the workspace holds (heldCounts). Until the limits are
 *   read every limit is a dash; a field the WFE leaves out is zero
 *   (grpc-gateway drops defaults), and a draft's tables at zero have no
 *   limit.
 *
 * @example
 * limitsView(undefined, { questionsPerHour: 30 }, {})
 *   .sections.find((s) => s.label === "Analyst")?.rows[0];
 * // { key: "questionsPerHour", label: "Questions asked an hour", limit: "30", hint: "Across the workspace" }
 */
export function limitsView(
  usage: FoundryUsage | undefined,
  limits: FoundryLimits | undefined,
  counts: HeldCounts,
): LimitsView {
  const l = limits,
    usd = (v: string | undefined) => (l ? formatUsd(v) : PLACEHOLDER),
    bytes = (v: string | undefined) => (l ? formatBytes(v) : PLACEHOLDER),
    count = (v: number | string | undefined) =>
      l ? formatNumber(v ?? 0) : PLACEHOLDER,
    held = (key: keyof HeldCounts, label: string, hint: string): LimitRow => ({
      key,
      label,
      hint,
      limit: count(l?.[key]),
      use: countUse(l && (l[key] ?? 0), counts[key]),
    });
  const month: LimitRow[] = usage
    ? capBars(usage).map((b) => ({
        key: b.task,
        label: b.label,
        hint: b.within
          ? "Part of Loads’ cap"
          : TASKS.find((t) => t.task === b.task)?.hint,
        limit: formatUsd(b.cap),
        use: {
          used: formatUsd(b.spent),
          fill: b.spentPct / 100,
          held: b.heldPct / 100,
          level: b.level,
          ...(b.held > 0 && {
            note: `${formatUsd(b.held)} held for ${heldFor(b.task)}`,
          }),
          said: `${b.value}${b.held > 0 ? `, ${formatUsd(b.held)} held for ${heldFor(b.task)}` : ""}, ${b.status}`,
        },
      }))
    : TASKS.filter((t) => !t.whenSent).map((t) => ({
        key: t.task,
        label: t.label,
        hint: t.within ? "Part of Loads’ cap" : t.hint,
        limit: PLACEHOLDER,
        use: {
          used: PLACEHOLDER,
          fill: 0,
          held: 0,
          level: "room",
          said: "Not read yet",
        },
      }));
  const sections: Omit<LimitSection, "level">[] = [
    {
      label: "Each load and question",
      rows: [
        {
          key: "loadMaxUsdMicros",
          label: "One load",
          limit: usd(l?.loadMaxUsdMicros),
          hint: "A load or extract stops once it has spent this",
        },
        {
          key: "questionMaxUsdMicros",
          label: "One question",
          limit: usd(l?.questionMaxUsdMicros),
        },
        {
          key: "granteeQuestionsMonthlyUsdMicros",
          label: "A restricted member’s questions each month",
          limit: usd(l?.granteeQuestionsMonthlyUsdMicros),
          hint: "Within the workspace’s cap",
        },
      ],
    },
    {
      label: "Documents",
      rows: [
        held(
          "uploadedDocuments",
          "Uploaded documents",
          "A connection’s documents don’t count",
        ),
        held(
          "documentSets",
          "Document sets",
          "A connection’s sets don’t count; a draft reads at most this many",
        ),
        {
          key: "textDocumentMaxBytes",
          label: "A text document",
          limit: bytes(l?.textDocumentMaxBytes),
          hint: "Markdown, MDX or plain text",
        },
        {
          key: "tableDocumentMaxBytes",
          label: "A table file",
          limit: bytes(l?.tableDocumentMaxBytes),
          hint: "CSV, TSV, JSON, JSON Lines or Parquet",
        },
        {
          key: "pdfDocumentMaxBytes",
          label: "A PDF",
          limit: bytes(l?.pdfDocumentMaxBytes),
        },
        {
          key: "pdfMaxPages",
          label: "Pages read of a PDF",
          limit: count(l?.pdfMaxPages),
          hint: "A longer one isn’t read",
        },
        {
          key: "connectorSetDocuments",
          label: "Documents a connection keeps per set",
          limit: count(l?.connectorSetDocuments),
          hint: "The newest at the source",
        },
      ],
    },
    {
      label: "Synced data",
      rows: [
        held(
          "apiSources",
          "API sources",
          "Each takes pieces from your apps and agents",
        ),
        {
          key: "apiSourceTokens",
          label: "Send tokens per API source",
          limit: count(l?.apiSourceTokens),
        },
        {
          key: "syncedTableMaxRows",
          label: "Rows in a synced table",
          limit: count(l?.syncedTableMaxRows),
        },
        {
          key: "syncedTableMaxBytes",
          label: "A synced table",
          limit: bytes(l?.syncedTableMaxBytes),
          hint: "Uncompressed",
        },
        {
          key: "syncsRunning",
          label: "Syncs running at once",
          limit: count(l?.syncsRunning),
          hint: "API sources’ syncs count apart",
        },
      ],
    },
    {
      label: "Ontologies",
      rows: [
        {
          key: "generationTables",
          label: "Tables a draft reads",
          limit: !l
            ? PLACEHOLDER
            : l.generationTables
              ? formatNumber(l.generationTables)
              : "No limit",
          hint: "Synced tables and table files",
        },
        {
          key: "generationsPerHour",
          label: "Drafts started an hour",
          limit: count(l?.generationsPerHour),
        },
        {
          key: "loadsKept",
          label: "Loads kept per ontology",
          limit: count(l?.loadsKept),
          hint: "The current one included",
        },
      ],
    },
    {
      label: "Analyst",
      rows: [
        {
          key: "questionsPerHour",
          label: "Questions asked an hour",
          limit: count(l?.questionsPerHour),
          hint: "Across the workspace",
        },
        {
          key: "questionsRunning",
          label: "Questions running at once",
          limit: count(l?.questionsRunning),
          hint: "More wait their turn",
        },
        {
          key: "granteeQuestionsPerHour",
          label: "A restricted member’s questions an hour",
          limit: count(l?.granteeQuestionsPerHour),
        },
      ],
    },
  ];
  return {
    resets: usageView(usage).resets,
    month,
    sections: sections.map((s) => ({ ...s, level: fullest(s.rows) })),
  };
}
