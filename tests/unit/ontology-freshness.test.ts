import { describe, expect, it } from "vitest";
import { freshnessBadge } from "@/web/areas/ontology/model";

describe("freshnessBadge", () => {
  it("says what keeps a connector from syncing, first what a person must fix", () => {
    expect(freshnessBadge({ problem: "needs_sign_in" })).toEqual({
      status: "stale",
      label: "Needs signing in again",
    });
    expect(freshnessBadge({ problem: "paused" })).toEqual({
      status: "paused",
      label: "Syncs paused",
    });
    expect(
      freshnessBadge({
        problem: "failed",
        lastSyncStatus: "CONNECTOR_SYNC_STATUS_FAILED",
      }),
    ).toEqual({ status: "failed", label: "Last sync failed" });
    expect(freshnessBadge({ problem: "retrying" })).toEqual({
      status: "queued",
      label: "Retrying a sync",
    });
  });
  it("says a sync is running, else nothing", () => {
    expect(
      freshnessBadge({ lastSyncStatus: "CONNECTOR_SYNC_STATUS_RUNNING" }),
    ).toEqual({ status: "syncing", label: "Syncing" });
    expect(
      freshnessBadge({
        problem: "",
        lastSyncStatus: "CONNECTOR_SYNC_STATUS_SUCCEEDED",
      }),
    ).toBeNull();
    expect(freshnessBadge({})).toBeNull();
  });
});
