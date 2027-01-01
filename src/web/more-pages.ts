import type { QueryClient, QueryKey } from "@tanstack/react-query";

// Lists the WFE pages that the site polls whole: one cached answer holding
// the pages read so far, each later read of it reading as many again, so
// what Show more added stays through a poll.

type Paged = { nextPageToken?: string };
type Row = { id: string };
/** An answer's fields that hold its rows. */
type RowsOf<R> = {
  [K in keyof R]-?: NonNullable<R[K]> extends Row[] ? K : never;
}[keyof R];

/** `held` with the page after it: a row that moved between the reads once. */
function withPage<R extends Paged, K extends RowsOf<R>>(
  held: R,
  page: R,
  rows: K,
): R {
  const have = (held[rows] ?? []) as Row[],
    ids = new Set(have.map((r) => r.id));
  return {
    ...held,
    [rows]: [
      ...have,
      ...((page[rows] ?? []) as Row[]).filter((r) => !ids.has(r.id)),
    ],
    nextPageToken: page.nextPageToken,
  };
}

/**
 * Reads the list's first page, then the pages after it until it holds as many
 * rows as `held`, the answer it replaces, did.
 *
 * @example
 * await readHeld((token) => api(`/threads?pageToken=${token}`), "threads", cached); // both pages, once Show more read the second
 */
export async function readHeld<R extends Paged, K extends RowsOf<R>>(
  read: (pageToken: string) => Promise<R>,
  rows: K,
  held: R | undefined,
): Promise<R> {
  const count = (r?: R) => ((r?.[rows] ?? []) as Row[]).length;
  let list = await read("");
  while (list.nextPageToken && count(list) < count(held))
    list = withPage(list, await read(list.nextPageToken), rows);
  return list;
}

/**
 * Reads the page after those the cached list at `queryKey` holds into it.
 * Nothing when it holds them all, or was dropped meanwhile.
 */
export async function readMore<R extends Paged, K extends RowsOf<R>>(
  qc: QueryClient,
  queryKey: QueryKey,
  read: (pageToken: string) => Promise<R>,
  rows: K,
) {
  const token = qc.getQueryData<R>(queryKey)?.nextPageToken;
  if (!token) return;
  const page = await read(token);
  // A poll under way read as many pages as were held before this one.
  await qc.cancelQueries({ queryKey });
  qc.setQueryData<R>(queryKey, (list) => list && withPage(list, page, rows));
}
