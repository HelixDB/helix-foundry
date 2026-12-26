import "../workspace/workspace.css";
import type { ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { FOUNDER } from "../../../shared/deployment";
import { Button, Panel, Segmented, SkeletonText } from "../../kit";
import { useWorkspace } from "../../ui";
import { agentQueries, changeThreads } from "../agent/queries";
import { AUTO_SETTLE_CHOICES, autoSettleOf } from "./thread-organize";
import { errorText } from "../../api";

// Settings › Threads (mounted by the Settings area at /settings/threads):
// how long one of your Founder threads that isn't working stays unchanged
// before it moves to Settled at the foot of the sidebar's threads
// (thread-organize.ts). The setting is each person's in each workspace,
// kept by the WFE and read with the threads; a choice shows at once and is
// put back when the WFE refuses it.

export function ThreadSettings() {
  const { id: ws, notify } = useWorkspace(),
    qc = useQueryClient();
  const threads = useQuery({ ...agentQueries.threads(ws), enabled: FOUNDER });
  const panel = (body: ReactNode) => (
    <Panel
      title="Auto-settle"
      subtitle="Threads that aren’t working and haven’t changed in this long move to Settled. Pinned threads never settle."
      padded={false}
    >
      <div className="wk-pad">{body}</div>
    </Panel>
  );
  if (!FOUNDER || threads.data === "off")
    return panel(
      <p className="wk-note">
        Founder is off here, so there are no threads to settle.
      </p>,
    );
  if (threads.isPending) return panel(<SkeletonText lines={1} />);
  if (threads.isError)
    return panel(
      <p className="wk-note" role="alert">
        Couldn’t read the setting. {errorText(threads.error)}{" "}
        <Button size="sm" onClick={() => void threads.refetch()}>
          Retry
        </Button>
      </p>,
    );
  return panel(
    <Segmented
      label="Auto-settle"
      value={autoSettleOf(threads.data.autoSettle)}
      onChange={(v) => {
        const choice = AUTO_SETTLE_CHOICES.find((c) => c.value === v);
        if (!choice) return;
        void changeThreads(qc, ws, {
          kind: "autoSettle",
          autoSettle: choice.value,
        })
          .then(() =>
            notify(
              choice.label === "Off"
                ? "Auto-settle turned off"
                : `Threads now settle after ${choice.label}`,
            ),
          )
          .catch((e: unknown) => notify(errorText(e), true));
      }}
      options={[...AUTO_SETTLE_CHOICES]}
    />,
  );
}
