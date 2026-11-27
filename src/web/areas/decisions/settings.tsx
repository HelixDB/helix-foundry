import "./goals.css";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, Panel, SkeletonText } from "../../kit";
import { useWorkspace } from "../../ui";
import {
  AiGate,
  OwnKeyGate,
  isAiNotConfigured,
  useAiConfigured,
} from "../workspace/ai-gate";
import { isProRequired } from "../workspace/plan";
import { findingQueries, updateSettings, type SettingsChange } from "./api";
import { FAMILY_LABELS, type Family, type Settings } from "./model";
import {
  MUTABLE,
  aiSwitch,
  capInput,
  parseCap,
  spendLine,
  toggleMuted,
} from "./settings-model";

// Settings › Decisions: the owner's switches for findings: whether runs
// are made at all, "Find decisions with AI" (the model swarm, the hunters
// and hunt drafts, off until an owner turns it on) with its monthly cap, and
// the families of findings not to make. Admins and members read them.
// Insights, changes and every lead need no AI.

export function DecisionsTab() {
  const { id, role, grantee } = useWorkspace();
  const query = useQuery({ ...findingQueries.settings(id), enabled: !grantee });
  const s = query.data;
  if (query.isPending)
    return (
      <Panel title="Decisions">
        <SkeletonText lines={4} />
      </Panel>
    );
  if (!s)
    return (
      <Panel title="Decisions">
        <p role="alert" className="hf-form-error">
          Couldn’t read the settings. {query.error?.message}
        </p>
        <Button size="sm" onClick={() => void query.refetch()}>
          Retry
        </Button>
      </Panel>
    );
  return <SettingsForm settings={s} owner={role === "owner"} />;
}

function SettingsForm({
  settings: s,
  owner,
}: {
  settings: Settings;
  owner: boolean;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient(),
    aiReady = useAiConfigured();
  const [pending, setPending] = useState(false),
    [gate, setGate] = useState<unknown>(null),
    [cap, setCap] = useState(
      capInput(s.monthlyUsdMicros ?? s.effectiveMonthlyUsdMicros),
    );
  const ai = aiSwitch(s),
    parsed = parseCap(cap),
    spend = spendLine(s);
  const change = async (c: SettingsChange, said: string) => {
    setPending(true);
    setGate(null);
    try {
      qc.setQueryData(
        findingQueries.settings(id).queryKey,
        await updateSettings(id, c),
      );
      notify(said);
    } catch (e) {
      if (isProRequired(e) || isAiNotConfigured(e)) setGate(e);
      else notify((e as Error).message, true);
    } finally {
      setPending(false);
    }
  };
  return (
    <>
      <Panel
        title="Decisions"
        subtitle="Insights, changes and decisions found in your data, and leads from your hunts. Leads and most findings are found by code, with no AI."
      >
        <div className="wk-pad dg-settings">
          <label className="checkbox">
            <input
              type="checkbox"
              role="switch"
              checked={s.enabled}
              disabled={!owner || pending}
              onChange={(e) =>
                void change(
                  { enabled: e.target.checked },
                  e.target.checked ? "Decisions are on" : "Decisions are off",
                )
              }
            />
            Find decisions in my data
          </label>
          <label className="checkbox">
            <input
              type="checkbox"
              role="switch"
              checked={s.agentEnabled && !ai.disabled}
              disabled={!owner || pending || ai.disabled || !s.enabled}
              onChange={(e) =>
                void change(
                  { agentEnabled: e.target.checked },
                  e.target.checked
                    ? "Finding decisions with AI is on"
                    : "Finding decisions with AI is off",
                )
              }
            />
            Find decisions with AI
          </label>
          <p className="wk-note">
            {ai.note ??
              "Several AI agents look for what needs a decision, and draft hunts from your words. It spends your monthly cap; nothing it writes is trusted until code checks it."}
          </p>
          {aiReady === false && <AiGate action="Finding decisions with AI" />}
          {!!gate &&
            (isProRequired(gate) ? (
              <OwnKeyGate />
            ) : (
              <AiGate action="Finding decisions with AI" />
            ))}
          <label className="hf-field dg-cap">
            <span>Monthly cap for AI</span>
            <input
              type="text"
              inputMode="decimal"
              value={cap}
              disabled={!owner || pending}
              aria-invalid={!parsed.ok}
              aria-describedby="dg-cap-help"
              onChange={(e) => setCap(e.target.value)}
            />
            <small id="dg-cap-help">
              {parsed.ok ? spend.text : parsed.error}
            </small>
          </label>
          <div className="dg-bar" aria-hidden>
            <span style={{ width: `${Math.round(spend.fill * 100)}%` }} />
          </div>
          {owner && (
            <div className="hf-form-actions">
              <Button
                variant="primary"
                pending={pending}
                disabled={
                  !parsed.ok ||
                  parsed.micros ===
                    (s.monthlyUsdMicros ?? s.effectiveMonthlyUsdMicros)
                }
                onClick={() =>
                  parsed.ok &&
                  void change(
                    { monthlyUsdMicros: parsed.micros },
                    "The cap is saved",
                  )
                }
              >
                Save cap
              </Button>
            </div>
          )}
          {!owner && (
            <p className="wk-note">An owner of this workspace changes these.</p>
          )}
        </div>
      </Panel>
      <Panel
        title="Muted kinds"
        subtitle="Findings of a muted kind are not made, and the ones open are left to age out."
      >
        <div className="wk-pad dg-families">
          {MUTABLE.map((f: Family) => (
            <label key={f} className="checkbox">
              <input
                type="checkbox"
                checked={s.mutedFamilies.includes(f)}
                disabled={!owner || pending}
                onChange={() =>
                  void change(
                    { mutedFamilies: toggleMuted(s.mutedFamilies, f) },
                    `${FAMILY_LABELS[f]} ${s.mutedFamilies.includes(f) ? "unmuted" : "muted"}`,
                  )
                }
              />
              {FAMILY_LABELS[f]}
            </label>
          ))}
        </div>
      </Panel>
    </>
  );
}
