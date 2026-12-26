import { Fragment } from "react";
import { Cpu, Settings } from "lucide-react";
import { DropdownMenu, MenuItem, MenuLabel, MenuSeparator } from "../../kit";
import { useWorkspace } from "../../ui";
import type { FounderChoices } from "../workspace/ai-api";
import { workspacePaths } from "../workspace/paths";
import { VendorMark } from "../workspace/vendor-mark";
import {
  DEFAULT_EFFORT_NAMES,
  EFFORT_NAMES,
  offeredPick,
  type FounderPick,
} from "./model";

/**
 * The composer's model chip: the model the next message runs on, by its
 * maker's mark and name, and its effort once one is picked. It opens a menu
 * of the models the thread's runtime offers (each with what a token costs
 * on it next to the default, where the price table knows; under each
 * provider's name where they run on several), the efforts the
 * chosen one takes, and, for owners and admins, Settings › AI models. A
 * pick changes no setting: it is the next message's (`onPick`), kept to
 * what `choices` offer.
 */
export function ModelPicker({
  choices,
  pick,
  onPick,
  onNavigate,
}: {
  choices: FounderChoices;
  pick: FounderPick;
  onPick: (pick: FounderPick) => void;
  onNavigate?: () => void;
}) {
  const { role } = useWorkspace();
  const shown = offeredPick(choices, pick),
    model = choices.models.find(
      (m) => m.id === (shown.model ?? choices.default),
    ),
    effort = shown.effort && EFFORT_NAMES[shown.effort],
    name = model?.label ?? "Default model";
  return (
    <DropdownMenu
      label={`Model: ${name}${effort ? `, ${effort} effort` : ""}. Choose the model Founder runs on`}
      side="top"
      align="end"
      className="ag-model-menu"
      triggerClassName="ag-model"
      trigger={
        <>
          <VendorMark vendor={model?.vendor} fallback={Cpu} decorative />
          <span className="ag-model-name">{name}</span>
          {effort && <span className="ag-model-effort">{effort}</span>}
        </>
      }
    >
      {!choices.models[0]?.provider && <MenuLabel>Model</MenuLabel>}
      {choices.models.map((m, i) => (
        <Fragment key={m.id}>
          {/* Models on several providers come under each one's name. */}
          {m.provider && m.provider !== choices.models[i - 1]?.provider && (
            <MenuLabel>{m.provider}</MenuLabel>
          )}
          <MenuItem
            checked={m.id === model?.id}
            hint={
              m.id === choices.default
                ? "Default"
                : m.price !== undefined
                  ? `${Number(m.price.toPrecision(2))}× cost`
                  : undefined
            }
            onSelect={() =>
              onPick(
                offeredPick(choices, { model: m.id, effort: shown.effort }),
              )
            }
          >
            <span className="ag-model-option">
              <VendorMark vendor={m.vendor} fallback={Cpu} decorative />
              {m.label}
            </span>
          </MenuItem>
        </Fragment>
      ))}
      {model && model.efforts.length > 0 && (
        <>
          <MenuSeparator />
          <MenuLabel>Effort</MenuLabel>
          <MenuItem
            checked={!shown.effort}
            hint={model.defaultEffort === "default" ? undefined : "Default"}
            onSelect={() => onPick({ ...shown, effort: undefined })}
          >
            {DEFAULT_EFFORT_NAMES[model.defaultEffort]}
          </MenuItem>
          {model.efforts
            // Low is the default of the OpenAI wires (in no pick's 8k
            // room) and of a Claude that thinks unasked: the item above.
            .filter(
              (e) =>
                !(
                  model.defaultEffort === "low" &&
                  e === "FOUNDRY_AGENT_EFFORT_LOW"
                ),
            )
            .map((e) => (
              <MenuItem
                key={e}
                checked={shown.effort === e}
                onSelect={() =>
                  onPick(offeredPick(choices, { ...shown, effort: e }))
                }
              >
                {EFFORT_NAMES[e]}
              </MenuItem>
            ))}
        </>
      )}
      {role !== "member" && (
        <>
          <MenuSeparator />
          <MenuItem
            icon={Settings}
            to={workspacePaths.settings("ai")}
            onSelect={onNavigate}
          >
            AI settings
          </MenuItem>
        </>
      )}
    </DropdownMenu>
  );
}
