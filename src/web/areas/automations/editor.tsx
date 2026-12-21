import {
  Suspense,
  lazy,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import {
  Link,
  useNavigate,
  useParams,
  useSearchParams,
} from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BoxSelect,
  Check,
  ChevronRight,
  PanelRightClose,
  PanelRightOpen,
  Pencil,
  Play,
  Redo2,
  Trash2,
  Undo2,
  X,
} from "lucide-react";
import type {
  AutomationNode,
  AutomationSpec,
  FoundryAutomation,
  FoundryAutomationRun,
} from "../../../shared/wfe";
import { ApiError, sentence as asSentence, errorText } from "../../api";
import {
  Button,
  ButtonLink,
  Dialog,
  EmptyState,
  SkeletonText,
  Segmented,
  Splitter,
  Tabs,
  cx,
  formatNumber,
  plural,
  useMedia,
  useStoredState,
  useTitle,
} from "../../kit";
import { useWorkspace } from "../../ui";
import { singleKeysOn } from "../../shell/single-keys";
import { useSendsEmail } from "../../workspaces";
import { Inspector, RemoveStep } from "./inspector";
import {
  KIND_HEADS,
  LIMITS,
  TEMPLATES,
  addStep,
  here,
  incomplete,
  parseSpec,
  placeNodes,
  placesOf,
  removeSelection,
  removeStep,
  stepStates,
  tidy,
  triggerOf,
  type Kind,
  type Names,
  type Places,
  type StepState,
  type TemplateId,
} from "./model";
import { Outline } from "./outline";
import { nodeIcon, stepTitle } from "./parts";
import { automationPaths as paths } from "./paths";
import {
  automationQueries,
  keepAutomation,
  pauseAutomation,
  runAutomation,
  saveLayout,
  updateAutomation,
  useNames,
} from "./queries";
import {
  ApproveDialog,
  ReviewDialog,
  changesOf,
  saveRefusal,
  type Draft,
} from "./review";
import {
  CancelRun,
  RunNotice,
  RunSteps,
  RunsList,
  StepOutcome,
  useRuns,
} from "./runs";
import { RunOntologies } from "./impact";
import { Timeline } from "./timeline";
import { Workbench } from "./workbench";
import {
  emptyHistory,
  eachKept,
  record,
  redo as redoStep,
  undo as undoStep,
  type Kept as KeptAs,
  type Moved,
  type Where,
} from "./history";
import { Problems, RunHead, SettingsPanel, Summary } from "./summary";

// An automation on its own page, as the Explorer lays its graph out: a slim
// bar (the way back, its name, renamed in place, the Editor, Runs and
// Settings tabs, Run now and the Live switch), the canvas filling
// everything under it, and an inspector as the right-hand sidebar that
// scrolls on its own, hidden and shown from the bar or ] and remembered:
// the automation's summary with nothing selected, the selected step's
// settings with one. Its owner edits the steps there and saves them through
// the review of what runs unattended; going Live approves the saved steps
// (or resumes it), going off pauses it. The Runs tab lists the runs beside
// the canvas, which colours each step by how the run open went, the
// inspector saying what each found. Settings holds its name, description,
// time zone, approval and deletion. A new one from a template (or from
// scratch) is a draft on the same page until its first save. On a phone
// the canvas only shows the steps, so the Editor tab is the outline, which
// edits them, and the inspector is a sheet; wider, Steps as a list (out of
// sight until a key focuses it) shows the outline for a keyboard. Where its steps are drawn is no
// change to them: moving steps on the canvas (or Tidy) saves on its own,
// apart from the draft, and keeps its approval (saveLayout).

const AutomationCanvas = lazy(() => import("./canvas"));

const TABS = ["editor", "runs", "settings"] as const;
type Tab = (typeof TABS)[number];
const INSPECTOR = "foundry.automations.inspector";
// The inspector's and the runs list's widths, as this browser chose by
// their edges, and what the canvas keeps beside them.
const SIDE = {
    key: "foundry.automations.inspector.width",
    of: 360,
    min: 320,
    max: 560,
  },
  RUNS = { key: "foundry.automations.runs.width", of: 300, min: 240, max: 420 },
  STAGE_MIN = 360;
/** A stored width within its bounds; anything else is its default. */
const widthOf = (stored: string, w: typeof SIDE) => {
  const n = Number(stored);
  return stored.trim() && Number.isFinite(n)
    ? Math.round(Math.min(w.max, Math.max(w.min, n)))
    : w.of;
};
/** A draft kept to undo or redo to (history.ts), or where steps moved on the canvas were. */
type Kept = KeptAs<Draft, FoundryAutomation>;
type Entry = Kept | Moved<Places>;
/** A change to every kept draft (a rename, a move, a save), leaving moves be. */
const keptOnly =
  (f: (k: Kept) => Kept) =>
  (k: Entry): Entry =>
    "places" in k ? k : f(k);
/** Nothing selected. */
const NONE: ReadonlySet<string> = new Set();
/** How soon after the last key typing goes on as one change, in ms. */
const TYPING_MS = 1000;
/** Steps moved on the canvas save this long after the last move. */
const LAYOUT_SAVE_MS = 800;
/** "Layout saved" shows this long. */
const LAYOUT_SAVED_MS = 2500;

/** /automations/:id and /automations/:id/runs/:runId. */
export function AutomationPage() {
  const { automationId = "", runId } = useParams(),
    { id: ws } = useWorkspace();
  const query = useQuery(automationQueries.automation(ws, automationId));
  const a = query.data?.automation;
  if (!a)
    return (
      <Frame bar={<Crumbs name={query.isPending ? "Agent" : "Gone"} />}>
        <div className="au-frame">
          {query.isPending ? (
            <SkeletonText lines={6} />
          ) : (
            <EmptyState
              title={
                query.error instanceof ApiError && query.error.status === 404
                  ? "This agent is gone"
                  : "Couldn’t load the agent"
              }
              text={errorText(query.error)}
              action={
                <ButtonLink to={paths.newAutomation()}>New agent</ButtonLink>
              }
            />
          )}
        </div>
      </Frame>
    );
  return (
    <Editor
      key={automationId}
      automation={a}
      runId={runId}
      template="blank"
      refreshFailed={query.isRefetchError}
    />
  );
}

/**
 * /automations/new?template=&ontology=: a draft from a template, on the
 * canvas, until its first save, on the ontology named when the workspace
 * lists it, else its first.
 */
export function DraftPage({
  templateId,
  ontologyId,
}: {
  templateId: string;
  ontologyId?: string;
}) {
  const { id: ws } = useWorkspace(),
    lists = useNames(ws);
  const template =
    TEMPLATES.find((t) => t.id === templateId) ??
    TEMPLATES.find((t) => t.id === "blank")!;
  // The template with the workspace's first of each target, once read.
  const start = useMemo<Draft | undefined>(
    () =>
      lists.ready
        ? template.build({
            timeZone: here(),
            connector: lists.connectors[0],
            ontology:
              lists.ontologies.find((o) => o.id === ontologyId) ??
              lists.ontologies[0],
            set: lists.sets[0],
          })
        : undefined,
    [lists.ready, template, ontologyId],
  );
  if (!start)
    return (
      <Frame bar={<Crumbs name="New agent" />}>
        <div className="au-frame">
          <SkeletonText lines={6} />
        </div>
      </Frame>
    );
  return <Editor key={template.id} start={start} template={template.id} />;
}

/** The page's frame: the bar, then what fills the rest of the viewport. */
export function Frame({
  bar,
  children,
}: {
  bar: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="au-page">
      <header className="au-top">{bar}</header>
      {children}
    </div>
  );
}

/** The way to the agents' page (a new one's), and the name (a heading, or what renames it). */
export function Crumbs({
  name,
  children,
}: {
  name: string;
  children?: ReactNode;
}) {
  useTitle(name);
  return (
    <nav className="au-crumbs" aria-label="Breadcrumbs">
      <Link to={paths.automations()} className="au-crumb">
        Agents
      </Link>
      <ChevronRight size={14} aria-hidden className="au-crumb-sep" />
      {children ?? <h1 className="au-crumb-name">{name}</h1>}
    </nav>
  );
}

/** The name, renamed in place by its owner: Enter or leaving saves, Escape cancels. */
function NameInPlace({
  name,
  canRename,
  onSave,
}: {
  name: string;
  canRename: boolean;
  onSave: (name: string) => Promise<void>;
}) {
  const [editing, setEditing] = useState(false),
    [value, setValue] = useState(name),
    [saving, setSaving] = useState<string | null>(null);
  // Enter's or Escape's blur, as the field goes, must not finish again.
  const open = useRef(false);
  const finish = (keep: boolean) => {
    if (!open.current) return;
    open.current = false;
    setEditing(false);
    const next = value.trim();
    if (keep && next && next !== name) {
      setSaving(next);
      void onSave(next).finally(() => setSaving(null));
    }
  };
  if (editing)
    return (
      <input
        className="au-name-input"
        value={value}
        maxLength={LIMITS.name}
        autoFocus
        aria-label="Name"
        onFocus={(e) => e.currentTarget.select()}
        onChange={(e) => setValue(e.target.value)}
        onBlur={() => finish(true)}
        onKeyDown={(e) => {
          // An IME's Enter and Escape are its composition's.
          if (e.nativeEvent.isComposing || e.keyCode === 229) return;
          if (e.key === "Enter") finish(true);
          if (e.key === "Escape") finish(false);
        }}
      />
    );
  return (
    <span className="au-crumb-title">
      <h1 className="au-crumb-name">{saving ?? name}</h1>
      {canRename && (
        <button
          type="button"
          className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
          aria-label={`Rename ${name}`}
          title="Rename"
          onClick={() => {
            setValue(name);
            open.current = true;
            setEditing(true);
          }}
        >
          <Pencil size={13} aria-hidden />
        </button>
      )}
    </span>
  );
}

function Editor({
  automation: a,
  start,
  runId,
  template,
  refreshFailed,
}: {
  // The automation as saved, read again as it changes; none for a draft.
  automation?: FoundryAutomation;
  // A draft's first steps.
  start?: Draft;
  runId?: string;
  template: TemplateId;
  refreshFailed?: boolean;
}) {
  const { id: ws, user, notify } = useWorkspace(),
    navigate = useNavigate(),
    qc = useQueryClient(),
    lists = useNames(ws);
  // Whether notify steps email (useSendsEmail).
  const email = useSendsEmail();
  const phone = useMedia("(max-width: 760px)");
  const [params, setParams] = useSearchParams();
  const asked = params.get("tab") as Tab | null;
  // A run open shows on the canvas, or on its Timeline (?view=timeline).
  const timeline = params.get("view") === "timeline";
  // A draft has no runs yet.
  const tab: Tab = runId
    ? "runs"
    : asked && TABS.includes(asked) && (a || asked !== "runs")
      ? asked
      : "editor";
  const setTab = (next: string) =>
    navigate(
      a
        ? paths.automation(
            a.id,
            next === "runs" || next === "settings" ? next : undefined,
          )
        : "?" + new URLSearchParams({ template, tab: next }),
      { replace: !runId },
    );

  // What is saved, and what this page changes: a draft of its name,
  // description and steps, from the automation as it was when the first
  // change was made (`base`, which a save names, so it never writes over a
  // change made elsewhere: the WFE refuses it). A new one is all draft, its
  // one token making a retried create the same automation.
  const saved = useMemo<Draft | undefined>(() => {
    const read = a && parseSpec(a.specJson || "");
    return a && read?.ok
      ? {
          name: a.name || "",
          description: a.description || "",
          spec: read.spec,
        }
      : undefined;
  }, [a?.name, a?.description, a?.specJson]);
  const [draft, setDraft] = useState<Draft | null>(start ?? null),
    [base, setBase] = useState<FoundryAutomation | undefined>(undefined),
    [token] = useState(() => crypto.randomUUID());
  const current = draft ?? saved;
  const editable = !a || !!a.canEdit;
  // Undo and redo (history.ts): the draft before each change with the
  // automation it builds on and the tab it was made on. Typing on in one
  // text field of one step is one change (TYPING_MS between keys); the
  // field's own undo works inside it. A rename, saved at once, is no change
  // to undo: it goes into every kept draft too, so none brings back an old
  // name. A move saves at once too and goes into every kept draft, but is
  // an entry of its own, which puts the steps back (and saves that);
  // arrow-key nudges of one selection in a row are one move. Undoing a
  // change another tab shows says so.
  const [history, setHistory] = useState(emptyHistory<Entry>);
  const typed = useRef<{ field: Element; step?: string; at: number } | null>(
    null,
  );
  const where: Where = tab === "settings" ? "settings" : "steps";
  const show = (k: Omit<Kept, "where">) => {
    typed.current = null;
    setDraft(k.draft);
    setBase(k.base);
  };
  // `goesOn`: a change that goes on from the last (a nudge of the same
  // steps), kept as one; else typing on in one field is.
  const change = (next: Partial<Draft>, goesOn?: boolean) => {
    if (!current) return;
    // With the places moved and not saved yet, which the layout's save
    // would otherwise take back from under it.
    const drawn = { ...current, spec: shownSpecOf(current.spec, moved) },
      to = {
        ...drawn,
        ...next,
        spec: shownSpecOf(next.spec ?? drawn.spec, moved),
      };
    // Nothing changed (a tidy of tidy steps): nothing to undo.
    if (JSON.stringify(to) === JSON.stringify(drawn)) return;
    const field = document.activeElement?.matches(
        "textarea, input:not([type=checkbox]):not([type=radio])",
      )
        ? document.activeElement
        : null,
      now = performance.now(),
      was = typed.current,
      merge =
        goesOn ??
        (!!field &&
          was?.field === field &&
          was.step === selected &&
          now - was.at < TYPING_MS);
    typed.current = field ? { field, step: selected, at: now } : null;
    if (goesOn === undefined) nudged.current = undefined;
    setHistory((h) => record(h, { draft, base, where }, merge));
    setDraft(to);
    if (a && !base) setBase(a);
  };
  const go = (step: typeof undoStep) => {
    // A move puts its steps back, and keeps where they are now to go
    // forward to.
    const to = step === undoStep ? history.past.at(-1) : history.future[0];
    if (!to) return undefined;
    return () => {
      const done = step<Entry>(
        history,
        "places" in to
          ? {
              places: Object.fromEntries(
                Object.keys(to.places).flatMap((id) => {
                  const p = placed?.nodes.find((n) => n.id === id)?.position;
                  return p ? [[id, p]] : [];
                }),
              ),
            }
          : { draft, base },
      )!;
      setHistory(done.history);
      nudged.current = undefined;
      if ("places" in done.to) move(done.to.places, "undo");
      else show(done.to);
      if (done.to.where !== where)
        notify(
          step === undoStep
            ? done.to.where === "settings"
              ? "Undid a change on Settings"
              : "Undid a change to the steps"
            : done.to.where === "settings"
              ? "Redid a change on Settings"
              : "Redid a change to the steps",
        );
    };
  };
  const undo = go(undoStep),
    redo = go(redoStep);
  // ⌘Z or Ctrl+Z undoes, with Shift (or Ctrl+Y) redoes, on the Editor and
  // Settings tabs (whose changes it holds) outside a field (whose own undo
  // is its text's) and a dialog.
  useEffect(() => {
    if (tab === "runs" || !editable) return;
    const key = (e: KeyboardEvent) => {
      const k = e.key.toLowerCase(),
        again = (k === "z" && e.shiftKey) || (k === "y" && e.ctrlKey);
      if (!(e.metaKey || e.ctrlKey) || e.altKey || (k !== "z" && !again))
        return;
      const t = e.target as HTMLElement | null;
      // Text keeps its own undo; a box or a switch has none.
      if (
        t?.closest(
          "textarea, input:not([type=checkbox]):not([type=radio]), [contenteditable]",
        ) ||
        document.querySelector("dialog[open]")
      )
        return;
      e.preventDefault();
      (again ? redo : undo)?.();
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  });
  const setSpec = (spec: AutomationSpec) => change({ spec });
  // Discard can be undone too.
  const discard = () => {
    setHistory((h) => record(h, { draft, base, where }, false));
    show({ draft: null });
  };

  // Steps moved on the canvas and not saved yet: drawn there at once, over
  // the draft and the steps as saved, and saved on their own LAYOUT_SAVE_MS
  // after the last move (and at once when the page goes), one save at a
  // time, onto the automation as saved: never the draft's other changes,
  // which wait for Review and save. A draft takes the places too, so its
  // save keeps them.
  const [moved, setMoved] = useState<Places>({}),
    [layout, setLayout] = useState<"saving" | "saved" | undefined>(),
    movedNow = useRef(moved),
    saving = useRef<Promise<unknown>>(Promise.resolve()),
    mounted = useRef(true);
  const saveMoved = () => {
    const places = movedNow.current;
    if (!a || !Object.keys(places).length) return;
    if (mounted.current) setLayout("saving");
    saving.current = saving.current
      .then(() => saveLayout(qc, ws, a.id, places))
      .then(
        (done) => {
          if (!mounted.current) return;
          // What it sent is saved; what moved since waits for the next.
          setMoved((m) =>
            Object.fromEntries(
              Object.entries(m).filter(([id, p]) => places[id] !== p),
            ),
          );
          // A draft from the revision the places went onto goes on from the
          // automation they made: nothing else changed it meanwhile.
          if (done) {
            const onto = (b?: FoundryAutomation) =>
              b && b.revision === done.onto ? done.automation : b;
            setBase(onto);
            setHistory((h) =>
              eachKept(
                h,
                keptOnly((k) => ({ ...k, base: onto(k.base) })),
              ),
            );
          }
          setLayout("saved");
        },
        (e: unknown) => {
          if (!mounted.current) return;
          setLayout(undefined);
          setError(`Couldn’t save where its steps are. ${errorText(e)}`);
        },
      );
  };
  useEffect(() => {
    movedNow.current = moved;
    if (!Object.keys(moved).length) return;
    const t = setTimeout(saveMoved, LAYOUT_SAVE_MS);
    return () => clearTimeout(t);
  }, [moved]);
  useEffect(() => {
    if (layout !== "saved") return;
    const t = setTimeout(() => setLayout(undefined), LAYOUT_SAVED_MS);
    return () => clearTimeout(t);
  }, [layout]);
  // Leaving before the save is due saves at once.
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      saveMoved();
    };
  }, []);
  // Arrow-key nudges of the same steps, each within TYPING_MS of the last,
  // are one move to undo.
  const nudged = useRef<{ ids: string; at: number }>(undefined);
  // `how`: a drag or Tidy, an arrow key's nudge, or undo and redo putting
  // steps back (which keep no entry of their own).
  const move = (places: Places, how: "drag" | "nudge" | "undo" = "drag") => {
    if (!current) return;
    const at = placesOf(shownSpecOf(current.spec, moved)),
      changed = Object.fromEntries(
        Object.entries(places).filter(
          ([id, p]) => at[id] && (at[id].x !== p.x || at[id].y !== p.y),
        ),
      );
    if (!Object.keys(changed).length) return;
    const now = performance.now(),
      ids = Object.keys(changed).sort().join(" "),
      was = nudged.current,
      goesOn = how === "nudge" && was?.ids === ids && now - was.at < TYPING_MS;
    nudged.current = how === "nudge" ? { ids, at: now } : undefined;
    // A new one is all draft.
    if (!a) {
      if (how === "undo")
        return setDraft(
          (d) => d && { ...d, spec: placeNodes(d.spec, changed) },
        );
      return change({ spec: placeNodes(current.spec, changed) }, goesOn);
    }
    const moveIn = (d: Draft | null) =>
      d && { ...d, spec: placeNodes(d.spec, changed) };
    if (draft) setDraft(moveIn);
    setHistory((h) => {
      const all = eachKept(
        h,
        keptOnly((k) => ({ ...k, draft: moveIn(k.draft) })),
      );
      if (how === "undo") return all;
      const last = all.past.at(-1);
      return goesOn && last && "places" in last
        ? { ...all, future: [] }
        : record<Entry>(
            all,
            {
              places: Object.fromEntries(
                Object.keys(changed).map((id) => [id, at[id]!]),
              ),
              where: "steps",
            },
            false,
          );
    });
    setMoved((m) => ({ ...m, ...changed }));
  };
  // The steps as they stand, where the canvas draws them.
  const placed = useMemo(
    () => current && shownSpecOf(current.spec, moved),
    [current, moved],
  );

  // The steps selected: one shows its settings in the inspector, several
  // (a box, ⌘/Ctrl-click or ⌘/Ctrl+A on the canvas) how many, to delete.
  const [selection, setSelection] = useState<ReadonlySet<string>>(() => {
    const first = start?.spec.nodes.find((n) => incomplete(n))?.id;
    return first ? new Set([first]) : NONE;
  });
  const selected = selection.size === 1 ? [...selection][0] : undefined;
  // Another tab or run shows other steps: nothing is selected there.
  const shownAt = useRef(`${tab}/${runId}`);
  useEffect(() => {
    if (shownAt.current === `${tab}/${runId}`) return;
    shownAt.current = `${tab}/${runId}`;
    setSelection(NONE);
  }, [tab, runId]);
  const [shown, setShown] = useStoredState(INSPECTOR, "shown"),
    [sideStored, setSideStored] = useStoredState(SIDE.key, ""),
    [runsStored, setRunsStored] = useStoredState(RUNS.key, ""),
    sideWidth = widthOf(sideStored, SIDE),
    runsWidth = widthOf(runsStored, RUNS),
    bodyRef = useRef<HTMLDivElement>(null),
    sideRef = useRef<HTMLElement>(null),
    runsRef = useRef<HTMLElement>(null),
    sideId = useId(),
    runsId = useId(),
    [sheet, setSheet] = useState(false),
    [listed, setListed] = useState(false);
  // On a phone the steps are edited as a list, since the canvas there only
  // shows them; wider, the list is a keyboard's, from the bar.
  const outline = tab === "editor" && (phone || listed);
  const inspectorOpen = phone ? sheet : shown === "shown";
  const toggleInspector = () =>
    phone
      ? setSheet((v) => !v)
      : setShown(shown === "shown" ? "hidden" : "shown");
  // ] hides and shows the inspector, as on the Explorer.
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (
        e.key !== "]" ||
        !singleKeysOn() ||
        e.isComposing ||
        e.metaKey ||
        e.ctrlKey ||
        e.altKey ||
        t?.closest("input, textarea, select, [contenteditable], [role=menu]") ||
        document.querySelector("dialog[open]")
      )
        return;
      e.preventDefault();
      toggleInspector();
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  });
  const select = (id: string | undefined) => selectSteps(id ? [id] : []);
  const selectSteps = (ids: Iterable<string>) => {
    const next = new Set(ids);
    setSelection((was) =>
      next.size === was.size && [...next].every((id) => was.has(id))
        ? was
        : next.size
          ? next
          : NONE,
    );
    if (phone && next.size === 1) setSheet(true);
  };

  const [reviewing, setReviewing] = useState(false),
    [approving, setApproving] = useState(false),
    [pending, setPending] = useState<string | null>(null),
    [error, setError] = useState(""),
    // Why the Live switch can't change, shown once tapped.
    [whyShown, setWhyShown] = useState(false);
  const act = async (which: string, call: () => Promise<FoundryAutomation>) => {
    setPending(which);
    setError("");
    try {
      keepAutomation(qc, ws, await call());
    } catch (e) {
      setError(saveRefusal(e));
    } finally {
      setPending(null);
    }
  };

  const runs = useRuns(a),
    run = useQuery({
      ...automationQueries.run(ws, a?.id || "", runId || ""),
      enabled: !!a && !!runId,
    }).data?.run;
  // The run open, as it ran: its steps and how each went, to colour them.
  const ran = useMemo(
    () => (run ? parseSpec(run.specJson || "") : undefined),
    [run],
  );
  const states = useMemo(
    () =>
      tab === "runs" && run && ran?.ok ? stepStates(ran.spec, run) : undefined,
    [tab, run, ran],
  );

  if (!current)
    return (
      <Frame bar={<Crumbs name={a?.name || "Agent"} />}>
        <div className="au-frame">
          <EmptyState
            title="Its steps can’t be read"
            text="Foundry stored steps this page doesn’t know. Reload to update Foundry."
          />
        </div>
      </Frame>
    );

  // What the canvas shows: the steps as they stand; on Runs, as the run
  // open ran them, each coloured by how it went, else as saved (a draft
  // hasn't run).
  const shownSpec =
    tab === "runs"
      ? runId && ran?.ok
        ? ran.spec
        : (saved?.spec ?? current.spec)
      : (placed ?? current.spec);
  const canEditSteps = editable && tab === "editor";
  // The steps selected that are still there: one shows its settings,
  // several show as a group.
  const several = shownSpec.nodes.filter((n) => selection.has(n.id));
  const node = several.length === 1 ? several[0] : undefined;

  // Before a save: every step complete, the graph one a run can take, a name.
  const named = (id: string) => {
    const n = current.spec.nodes.find((x) => x.id === id);
    return n ? `“${stepTitle(n, lists.names, email, "brief")}”` : id;
  };
  const read = parseSpec(current.spec, named);
  // Compared as a save sends it: trimmed, and written as the WFE writes it,
  // its steps where the automation has them (moving them saves on its own).
  const before = a && parseSpec((base ?? a).specJson || "");
  const dirty =
    !!draft &&
    (!a ||
      !!changesOf(base ?? a, {
        ...draft,
        spec: placeNodes(
          read.ok ? read.spec : draft.spec,
          before?.ok ? placesOf(before.spec) : {},
        ),
      }));
  const missing = current.spec.nodes.flatMap((n) => {
    const why = incomplete(n);
    return why ? [{ id: n.id, text: `${named(n.id)}: ${why}.` }] : [];
  });
  const problems = [
    ...missing,
    // Only what starts it: the graph's own refusal names nodes.
    ...(current.spec.nodes.length < 2
      ? [{ id: undefined, text: "Add a step after what starts it." }]
      : !missing.length && !read.ok
        ? [{ id: read.nodeId, text: asSentence(read.error) }]
        : []),
    ...(current.name.trim()
      ? []
      : [{ id: undefined, text: "Give it a name." }]),
  ];
  const add = (kind: Exclude<Kind, "trigger">) => {
    const spec = current.spec,
      at = node && spec.nodes.find((n) => n.id === node.id);
    const after =
      at?.kind === "condition" &&
      spec.edges.filter((e) => e.from === at.id).length >= 2
        ? undefined
        : (at?.id ?? spec.nodes[spec.nodes.length - 1]?.id);
    const added = addStep(spec, kind, after);
    setSpec(added.spec);
    select(added.id);
  };

  const rename = async (name: string) => {
    if (!a) return change({ name });
    try {
      const sent = (base ?? a).revision;
      const renamed = await updateAutomation(ws, a.id, {
        expectedRevision: sent || "",
        name,
      });
      keepAutomation(qc, ws, renamed);
      // A draft made before or during the rename takes its new name, and
      // one built on the revision renamed goes on from the renamed
      // automation; kept drafts too. One built on an older revision keeps
      // it, so its save is still refused as changed elsewhere.
      const onto = (b?: FoundryAutomation) =>
        b && b.revision === sent ? renamed : b;
      setBase(onto);
      setDraft((d) => d && { ...d, name });
      setHistory((h) =>
        eachKept(
          h,
          keptOnly((k) =>
            k.draft
              ? { ...k, draft: { ...k.draft, name }, base: onto(k.base) }
              : k,
          ),
        ),
      );
    } catch (e) {
      setError(saveRefusal(e));
    }
  };
  const runNow = async () => {
    if (!a) return;
    setPending("run");
    setError("");
    try {
      const r = await runAutomation(ws, a.id, crypto.randomUUID());
      void qc.invalidateQueries({ queryKey: [ws, "automations"] });
      navigate(
        paths.automationRun(a.id, r.id, timeline ? "timeline" : undefined),
      );
    } catch (e) {
      setError(saveRefusal(e));
    } finally {
      setPending(null);
    }
  };
  const live = a?.status === "active";
  const liveWhy = !a
    ? "Save it first"
    : dirty
      ? "Save or discard your changes first"
      : live
        ? a.canPause
          ? undefined
          : "Only its owner, or an owner or admin, pauses it"
        : a.canApprove || a.canResume
          ? undefined
          : a.status === "needs_approval" && a.canEdit
            ? "Approve it in Foundry to go live"
            : "Only its owner turns it on";
  const flip = (on: boolean) => {
    if (!a) return;
    if (!on) return void act("pause", () => pauseAutomation(ws, a.id, true));
    if (a.status === "needs_approval") setApproving(true);
    else void act("resume", () => pauseAutomation(ws, a.id, false));
  };

  const bar = (
    <>
      <Crumbs name={current.name || "Untitled agent"}>
        {a ? (
          <NameInPlace
            key={current.name}
            name={current.name || a.name || "Agent"}
            canRename={!!a.canEdit}
            onSave={rename}
          />
        ) : (
          <input
            className="au-name-input"
            value={current.name}
            maxLength={LIMITS.name}
            placeholder="Name it"
            aria-label="Name"
            onChange={(e) => change({ name: e.target.value })}
          />
        )}
      </Crumbs>
      <Tabs
        label="Agent"
        idPrefix="au"
        className="au-tabs"
        value={tab}
        onChange={setTab}
        items={[
          { id: "editor", label: "Editor" },
          {
            id: "runs",
            // The runs read so far, and a + while there are more: they are
            // read a page at a time.
            label: (
              <>
                Runs
                {a && runs.query.data && (
                  <span className="hf-tab-count au-tab-count">
                    {formatNumber(runs.all.length)}
                    {runs.query.hasNextPage && "+"}
                  </span>
                )}
              </>
            ),
            disabled: !a,
          },
          { id: "settings", label: "Settings" },
        ]}
      />
      <div className="au-top-tools">
        {a && (
          <span className="au-layout-saved" role="status">
            {layout === "saving" ? (
              "Saving layout…"
            ) : layout === "saved" ? (
              <>
                <Check size={13} aria-hidden />
                Layout saved
              </>
            ) : null}
          </span>
        )}
        {(dirty || !a) && (
          <span className="au-unsaved">
            {a && <span className="au-muted">Unsaved changes</span>}
            {a && (
              <Button size="sm" onClick={discard}>
                Discard
              </Button>
            )}
            {!a && (
              <ButtonLink size="sm" to={paths.automations()}>
                Cancel
              </ButtonLink>
            )}
            <Button
              size="sm"
              variant="primary"
              disabled={!!problems.length}
              title={problems.length ? problems[0]!.text : undefined}
              onClick={() => setReviewing(true)}
            >
              Review and save
            </Button>
          </span>
        )}
        {a?.canRun && !dirty && (
          <Button
            size="sm"
            icon={Play}
            pending={pending === "run"}
            disabled={!!pending}
            onClick={() => void runNow()}
          >
            Run now
          </Button>
        )}
        {/* Out of sight until a key focuses it, or while it shows the list:
            the canvas's edits take a pointer. */}
        {!phone && tab === "editor" && (
          <button
            type="button"
            className={cx(
              "hf-btn hf-btn--ghost hf-btn--sm au-list-toggle",
              listed && "is-active",
            )}
            aria-pressed={listed}
            onClick={() => setListed((v) => !v)}
          >
            Steps as a list
          </button>
        )}
        {/* Off while it can't change, but still focusable: a tap, a key
            or a screen reader learns why. React reports the tap's change
            though it was prevented, so onChange checks again. */}
        <label className="checkbox au-live" title={liveWhy}>
          <input
            type="checkbox"
            role="switch"
            checked={live}
            disabled={!!pending}
            aria-disabled={!!liveWhy || undefined}
            aria-describedby={liveWhy ? "au-live-why" : undefined}
            onClick={(e) => {
              if (!liveWhy) return;
              e.preventDefault();
              setWhyShown(true);
            }}
            onChange={(e) => !liveWhy && flip(e.target.checked)}
          />
          Live
          {liveWhy && (
            <span id="au-live-why" className="hf-sr-only">
              {liveWhy}
            </span>
          )}
        </label>
        <button
          type="button"
          className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
          aria-label={
            inspectorOpen ? "Hide the inspector" : "Show the inspector"
          }
          aria-pressed={inspectorOpen}
          aria-keyshortcuts="]"
          title={`${inspectorOpen ? "Hide" : "Show"} the inspector (])`}
          onClick={toggleInspector}
        >
          {inspectorOpen ? (
            <PanelRightClose size={16} aria-hidden />
          ) : (
            <PanelRightOpen size={16} aria-hidden />
          )}
        </button>
      </div>
    </>
  );

  const notes = (
    <>
      {/* Why Save waits, in sight wherever the inspector is. */}
      {(dirty || !a) && problems.length > 0 && (
        <div className="au-strip is-warning">
          <Problems
            problems={problems}
            {...(tab === "editor" && { onSelect: select })}
          />
        </div>
      )}
      {whyShown && liveWhy && (
        <p className="au-strip is-muted" role="status">
          <span>{liveWhy}.</span>
          <button
            type="button"
            className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
            aria-label="Dismiss"
            onClick={() => setWhyShown(false)}
          >
            <X size={14} aria-hidden />
          </button>
        </p>
      )}
      {refreshFailed && (
        <p className="au-strip is-muted" role="status">
          Couldn’t read it again: what shows may be out of date.
        </p>
      )}
      {error && (
        <p className="au-strip is-danger" role="alert">
          <span>{error}</span>
          <button
            type="button"
            className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
            aria-label="Dismiss"
            onClick={() => setError("")}
          >
            <X size={14} aria-hidden />
          </button>
        </p>
      )}
    </>
  );

  // The inspector: the selected step, the run open, or the summary.
  const step = node && (
    <StepPanel
      node={node}
      spec={shownSpec}
      lists={lists}
      email={email}
      editable={canEditSteps}
      readOnly={
        a?.canEdit
          ? "Edit its steps in the Editor tab."
          : "Only its owner changes its steps: it runs as them."
      }
      onChange={setSpec}
      onRemove={() => {
        setSpec(removeStep(current.spec, node.id));
        setSelection(NONE);
      }}
      outcome={
        tab === "runs" && run ? (
          // A Founder step at work, on its Workbench; another, what it did.
          node.kind === "assistant" ? (
            <Workbench
              run={run}
              node={node}
              step={run.nodes?.find((n) => n.nodeId === node.id)}
              spec={shownSpec}
              order={ran?.ok ? ran.order : []}
              states={states}
              lists={lists}
              email={email}
            />
          ) : (
            <StepOutcome
              node={node}
              step={run.nodes?.find((n) => n.nodeId === node.id)}
              run={run}
            />
          )
        ) : undefined
      }
      onBack={() => setSelection(NONE)}
    />
  );
  const inspector =
    step ??
    (several.length > 1 ? (
      <SelectionPanel
        steps={several}
        names={lists.names}
        email={email}
        onSelect={select}
        onClear={() => setSelection(NONE)}
        {...(canEditSteps && {
          onDelete: (ids: string[]) => {
            setSpec(removeSelection(current.spec, ids, []));
            setSelection(NONE);
          },
        })}
      />
    ) : tab === "runs" && a && runId ? (
      run && ran ? (
        <RunPanel
          automation={a}
          run={run}
          order={ran.ok ? ran.order : []}
          nodes={ran.ok ? ran.spec.nodes : []}
          states={states}
          lists={lists}
          email={email}
          onSelect={select}
        />
      ) : (
        <SkeletonText lines={5} />
      )
    ) : (
      <Summary
        automation={a}
        draft={current}
        saved={saved}
        mine={!a || a.ownerUserId === user.id}
        runs={runs.all}
        lists={lists}
        onApprove={() => setApproving(true)}
        onRuns={() => setTab("runs")}
      />
    ));

  const stage =
    tab === "settings" ? (
      <SettingsPanel
        automation={a}
        draft={current}
        editable={editable}
        onChange={change}
        onApprove={() => setApproving(true)}
        lists={lists}
        email={email}
      />
    ) : outline ? (
      <div className="au-outline-stage">
        {canEditSteps && (
          <div className="au-outline-tools">
            <button
              type="button"
              className="hf-btn hf-btn--ghost hf-btn--sm"
              aria-keyshortcuts="Meta+Z Control+Z"
              disabled={!undo}
              onClick={undo}
            >
              <Undo2 size={15} aria-hidden />
              Undo
            </button>
            <button
              type="button"
              className="hf-btn hf-btn--ghost hf-btn--sm"
              aria-keyshortcuts="Meta+Shift+Z Control+Shift+Z Control+Y"
              disabled={!redo}
              onClick={redo}
            >
              <Redo2 size={15} aria-hidden />
              Redo
            </button>
          </div>
        )}
        <Outline
          spec={shownSpec}
          names={lists.names}
          email={email}
          selected={node?.id}
          onSelect={select}
          {...(canEditSteps && { onChange: setSpec })}
        />
      </div>
    ) : timeline && a && run && ran?.ok && states ? (
      <div className="au-timeline-stage">
        <Timeline
          automation={a}
          run={run}
          spec={ran.spec}
          order={ran.order}
          states={states}
          runs={runs.all}
          names={lists.names}
          email={email}
          selected={node?.id}
          onSelect={select}
        />
      </div>
    ) : (
      <Suspense fallback={<div className="au-flow" aria-busy="true" />}>
        <AutomationCanvas
          key={tab === "runs" ? `run:${runId || ""}` : "steps"}
          spec={shownSpec}
          lists={lists}
          email={email}
          states={states}
          {...(states && run && { run })}
          selected={selection}
          onSelect={selectSteps}
          {...(canEditSteps &&
            !phone && {
              onChange: setSpec,
              onMove: move,
              onAdd: add,
              onTidy: () => move(placesOf(tidy(current.spec))),
              history: { undo, redo },
            })}
          label={
            states
              ? "Its steps on a canvas, coloured by how each went"
              : "Steps on a canvas"
          }
        />
      </Suspense>
    );

  return (
    <div className="au-page">
      <header className="au-top">{bar}</header>
      {notes}
      <div
        ref={bodyRef}
        className="au-body"
        style={
          {
            "--au-side-width": `${sideWidth}px`,
            "--au-runs-width": `${runsWidth}px`,
          } as CSSProperties
        }
      >
        {tab === "runs" && a && (
          <aside
            ref={runsRef}
            id={runsId}
            className="au-runs"
            aria-label="Its runs"
          >
            <div className="au-runs-scroll">
              <RunsList
                automation={a}
                runs={runs}
                open={runId}
                view={timeline ? "timeline" : undefined}
                trigger={saved ? triggerOf(saved.spec).config : undefined}
                names={lists.names}
              />
            </div>
            <Splitter
              side="right"
              label="Resize runs"
              value={runsWidth}
              min={RUNS.min}
              max={() =>
                Math.min(
                  RUNS.max,
                  (bodyRef.current?.clientWidth ?? Infinity) -
                    (sideRef.current?.offsetWidth ?? 0) -
                    STAGE_MIN,
                )
              }
              defaultValue={RUNS.of}
              controls={runsId}
              valueText={(w) => `Runs ${w} pixels`}
              onPreview={(w) =>
                bodyRef.current?.style.setProperty("--au-runs-width", `${w}px`)
              }
              onCommit={(w) => setRunsStored(w === RUNS.of ? "" : String(w))}
            />
          </aside>
        )}
        <div
          className={cx("au-stage", tab === "settings" && "is-page")}
          role="tabpanel"
          id={`au-panel-${tab}`}
          aria-labelledby={`au-tab-${tab}`}
        >
          {stage}
          {tab === "runs" && runId && !outline && (
            <div className="au-view-switch">
              <Segmented
                label="Show the run as"
                value={timeline ? "timeline" : "canvas"}
                options={[
                  { value: "canvas", label: "Canvas" },
                  { value: "timeline", label: "Timeline" },
                ]}
                onChange={(v) =>
                  setParams(
                    (p) => {
                      if (v === "timeline") p.set("view", "timeline");
                      else p.delete("view");
                      return p;
                    },
                    { replace: true },
                  )
                }
              />
            </div>
          )}
        </div>
        {!phone && inspectorOpen && (
          <aside
            ref={sideRef}
            id={sideId}
            className="au-side"
            aria-label="Inspector"
          >
            <Splitter
              side="left"
              reverse
              label="Resize inspector"
              value={sideWidth}
              min={SIDE.min}
              max={() =>
                Math.min(
                  SIDE.max,
                  (bodyRef.current?.clientWidth ?? Infinity) -
                    (runsRef.current?.offsetWidth ?? 0) -
                    STAGE_MIN,
                )
              }
              defaultValue={SIDE.of}
              controls={sideId}
              valueText={(w) => `Inspector ${w} pixels`}
              onPreview={(w) =>
                bodyRef.current?.style.setProperty("--au-side-width", `${w}px`)
              }
              onCommit={(w) => setSideStored(w === SIDE.of ? "" : String(w))}
            />
            <div className="au-side-scroll">{inspector}</div>
          </aside>
        )}
      </div>
      {phone && sheet && (
        <Dialog
          title={node ? "Step" : current.name || "Agent"}
          variant="drawer"
          onClose={() => setSheet(false)}
        >
          <div className="au-sheet">{inspector}</div>
        </Dialog>
      )}
      {reviewing && read.ok && (
        <ReviewDialog
          draft={{ ...current, spec: read.spec }}
          base={a ? (base ?? a) : undefined}
          token={token}
          onBase={(saved) => {
            if (!a) return;
            // Kept drafts built on the revision saved go on from it too.
            const was = (base ?? a).revision,
              onto = (b?: FoundryAutomation) =>
                b && b.revision === was ? saved : b;
            setBase(saved);
            setHistory((h) =>
              eachKept(
                h,
                keptOnly((k) => ({ ...k, base: onto(k.base) })),
              ),
            );
          }}
          template={template}
          lists={lists}
          email={email}
          onClose={() => setReviewing(false)}
          onSaved={(saved) => {
            keepAutomation(qc, ws, saved);
            setReviewing(false);
            // Saved: nothing before it to go back to.
            show({ draft: null });
            setHistory(emptyHistory<Entry>());
            if (!a) navigate(paths.automation(saved.id), { replace: true });
          }}
        />
      )}
      {approving && a && saved && (
        <ApproveDialog
          automation={a}
          spec={saved.spec}
          lists={lists}
          email={email}
          onClose={() => setApproving(false)}
          onApproved={(approved) => {
            keepAutomation(qc, ws, approved);
            setApproving(false);
          }}
        />
      )}
    </div>
  );
}

/** The steps with those moved on the canvas where they were moved to. */
const shownSpecOf = (spec: AutomationSpec, moved: Places) =>
  Object.keys(moved).length ? placeNodes(spec, moved) : spec;

/**
 * Several steps selected: how many and which, each opening on its own, with
 * Delete (never what starts it: every agent has one) and Clear selection.
 */
function SelectionPanel({
  steps,
  names,
  email,
  onSelect,
  onClear,
  onDelete,
}: {
  steps: AutomationNode[];
  names: Names;
  email: boolean;
  onSelect: (id: string) => void;
  onClear: () => void;
  // Unset while the steps only show.
  onDelete?: (ids: string[]) => void;
}) {
  const gone = steps.filter((n) => n.kind !== "trigger").map((n) => n.id);
  return (
    <div className="au-side-body">
      <div className="au-summary-head">
        <span className="au-summary-icon" aria-hidden>
          <BoxSelect size={15} />
        </span>
        <h2 className="au-figures">{plural(steps.length, "step")} selected</h2>
      </div>
      <ul className="au-selection" aria-label="Steps selected">
        {steps.map((n) => {
          const Icon = nodeIcon(n);
          return (
            <li key={n.id}>
              <button
                type="button"
                className="au-selection-step"
                onClick={() => onSelect(n.id)}
              >
                <Icon size={14} aria-hidden />
                <span>{stepTitle(n, names, email, "brief")}</span>
              </button>
            </li>
          );
        })}
      </ul>
      <div className="au-selection-actions">
        {onDelete && (
          <Button
            size="sm"
            variant="danger"
            icon={Trash2}
            disabledReason={
              gone.length ? undefined : "What starts it can’t be deleted"
            }
            aria-keyshortcuts="Delete Backspace"
            onClick={() => onDelete(gone)}
          >
            {gone.length === steps.length
              ? "Delete steps"
              : `Delete ${plural(gone.length, "step")}`}
          </Button>
        )}
        <Button
          size="sm"
          variant="ghost"
          aria-keyshortcuts="Escape"
          onClick={onClear}
        >
          Clear selection
        </Button>
      </div>
      {onDelete && gone.length < steps.length && (
        <p className="au-summary-text">
          What starts it stays: every agent has one.
        </p>
      )}
    </div>
  );
}

/** The selected step: its settings (read only unless its owner edits the steps), and in a run, what it did. */
function StepPanel({
  node,
  spec,
  lists,
  email,
  editable,
  readOnly,
  onChange,
  onRemove,
  outcome,
  onBack,
}: {
  node: AutomationNode;
  spec: AutomationSpec;
  lists: ReturnType<typeof useNames>;
  email: boolean;
  editable: boolean;
  // Why it can't be changed here, said when it can't.
  readOnly: string;
  onChange: (spec: AutomationSpec) => void;
  onRemove: () => void;
  outcome?: ReactNode;
  onBack: () => void;
}) {
  const Icon = nodeIcon(node);
  return (
    <div className="au-side-body">
      <button type="button" className="au-side-back" onClick={onBack}>
        <ChevronRight size={13} aria-hidden className="au-flip" />
        Back to the summary
      </button>
      {outcome !== undefined ? (
        <div className="au-inspector">
          <div className="au-inspector-head">
            <Icon size={15} aria-hidden />
            <h2>{KIND_HEADS[node.kind]}</h2>
          </div>
          <p className="au-inspector-sum">
            {stepTitle(node, lists.names, email)}
          </p>
          {outcome ?? (
            <p className="au-hint">The run didn’t reach this step.</p>
          )}
        </div>
      ) : (
        <>
          <fieldset className="au-fieldset" disabled={!editable}>
            <Inspector
              node={node}
              spec={spec}
              lists={lists}
              email={email}
              onChange={onChange}
            />
          </fieldset>
          {editable && node.kind !== "trigger" && (
            <RemoveStep onRemove={onRemove} />
          )}
          {!editable && <p className="au-hint">{readOnly}</p>}
        </>
      )}
    </div>
  );
}

/** The run open: what started it, how it went, and each step, which opens on the canvas. */
function RunPanel({
  automation,
  run,
  order,
  nodes,
  states,
  lists,
  email,
  onSelect,
}: {
  automation: FoundryAutomation;
  run: FoundryAutomationRun;
  order: string[];
  nodes: AutomationNode[];
  states?: ReadonlyMap<string, StepState>;
  lists: ReturnType<typeof useNames>;
  email: boolean;
  onSelect: (id: string) => void;
}) {
  return (
    <div className="au-side-body">
      <RunHead run={run} automation={automation} lists={lists} />
      <CancelRun automationId={automation.id} run={run} />
      <RunNotice run={run} />
      {states ? (
        <RunSteps
          run={run}
          order={order}
          nodes={nodes}
          states={states}
          names={lists.names}
          email={email}
          onSelect={onSelect}
        />
      ) : run.status === "skipped" ? (
        <p className="au-hint">It was skipped, so none of its steps ran.</p>
      ) : (
        <p className="au-hint">Its steps can’t be read.</p>
      )}
      <RunOntologies run={run} />
    </div>
  );
}
