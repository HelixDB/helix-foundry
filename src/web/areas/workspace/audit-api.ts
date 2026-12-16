import { infiniteQueryOptions } from "@tanstack/react-query";
import type {
  FoundryAuditEvent,
  ListFoundryAuditEventsQuery,
  ListFoundryAuditEventsResponse,
} from "../../../shared/wfe";
import { api } from "../../api";
import {
  EXPORT_MAX,
  EXPORT_PAGE_SIZE,
  PAGE_SIZE,
  auditSearch,
} from "./audit-model";

// Settings › Security's audit log's calls (src/shared/wfe.ts "Workspace: audit log"):
// List a page at a time, and Export's pages for a download. The filter
// rides in every page's token, so a page is always asked with the query
// its first page was.

const at = (ws: string) =>
  `/v1/workspaces/${encodeURIComponent(ws)}/foundry/audit-events`;

/** The log for `query`, newest first, PAGE_SIZE events a page. */
export const auditQuery = (ws: string, query: ListFoundryAuditEventsQuery) =>
  infiniteQueryOptions({
    queryKey: [ws, "audit-events", query],
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) =>
      api<ListFoundryAuditEventsResponse>(
        `${at(ws)}?${auditSearch({ ...query, pageSize: PAGE_SIZE, pageToken: pageParam || undefined })}`,
        undefined,
        undefined,
        undefined,
        { signal },
      ),
    getNextPageParam: (last) => last.nextPageToken || undefined,
  });

/**
 * Every event `query` matches through Export, EXPORT_PAGE_SIZE a page, up
 * to EXPORT_MAX; `complete` is false when more were left. `onProgress`
 * hears the count after each page; `signal` stops between pages. Free is
 * refused (FOUNDRY_PRO_REQUIRED: isProRequired), and the WFE records the
 * export with its first page.
 */
export async function exportAudit(
  ws: string,
  query: ListFoundryAuditEventsQuery,
  onProgress: (count: number) => void,
  signal: AbortSignal,
): Promise<{ events: FoundryAuditEvent[]; complete: boolean }> {
  const events: FoundryAuditEvent[] = [];
  let token = "";
  // One page at a time: each page's token is the last one's answer.
  do {
    const page = await api<ListFoundryAuditEventsResponse>(
      `${at(ws)}:export?${auditSearch({ ...query, pageSize: EXPORT_PAGE_SIZE, pageToken: token || undefined })}`,
      undefined,
      undefined,
      undefined,
      { signal },
    );
    events.push(...(page.events || []));
    token = page.nextPageToken || "";
    onProgress(Math.min(events.length, EXPORT_MAX));
  } while (token && events.length < EXPORT_MAX);
  return {
    events: events.slice(0, EXPORT_MAX),
    complete: !token && events.length <= EXPORT_MAX,
  };
}
