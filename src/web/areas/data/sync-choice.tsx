import { Segmented } from "../../kit";

// How a new connection syncs, chosen before it is made: automatically (the
// default: its first sync starts once it is connected, then it syncs on its
// plan's schedule), or, only when the person asks for it, manual only, so
// nothing reads the source until someone presses Sync now. The key form
// sends the choice with its create; a sign-in carries it in this tab's
// entry to the callback's finish.

/** The choice of automatic syncs or manual only, for a new connection. */
export function SyncChoice({
  automatic,
  onChange,
}: {
  automatic: boolean;
  onChange: (automatic: boolean) => void;
}) {
  return (
    <div className="span2 dc-sync-choice">
      <Segmented
        label="How it syncs"
        value={automatic ? "automatic" : "manual"}
        onChange={(v) => onChange(v === "automatic")}
        options={[
          { value: "automatic", label: "Sync automatically" },
          { value: "manual", label: "Only when I press Sync now" },
        ]}
      />
      <small className="muted">
        {automatic
          ? "The first sync starts once it’s connected, then it syncs on a schedule."
          : "Nothing syncs until you press Sync now on the connection’s page."}
      </small>
    </div>
  );
}
