import "./subgraphs.css";
import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ShieldAlert } from "lucide-react";
import { ConfirmDialog, Tag } from "../../kit";
import { useWorkspace } from "../../ui";
import {
  SUBGRAPH_STATUS_WORDS,
  unverifiedSubgraphs,
  type UnverifiedSubgraph,
} from "./plan-model";
import { ontologyQueries } from "./queries";
import { useOntology } from "./scope";

// Make current's word on a split version's subgraphs: those nobody verified
// at their digest (drafted, changed since verified, or without a digest),
// listed as a warning wherever a version is made current, the sample's tour
// aside. It never blocks: a version that can't be read, or has nothing to
// warn of, is made current as it always was. MakeCurrent (./parts.tsx) and
// the Loads page's stage dialog show it in their own confirmation; the
// sites that make a version current with one click (Make current and load,
// a suggestion's Make it current, Add this link's) ask through
// useMakeCurrentConfirm, which confirms only when there is something to say.

/** What a version's subgraphs say before it is made current. */
export type Unverified =
  | { state: "loading" }
  | { state: "known"; subgraphs: UnverifiedSubgraph[] };

/**
 * The version's unverified subgraphs, read with the version (cached where
 * the page read it). Not asked yet (`enabled` false, no id) or unreadable,
 * it knows of none.
 */
export function useUnverifiedSubgraphs(
  versionId: string,
  enabled = true,
): Unverified {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const asked = enabled && !!versionId;
  const q = useQuery({
    ...ontologyQueries.version(ws, o, versionId),
    enabled: asked,
  });
  if (q.data)
    return {
      state: "known",
      subgraphs: unverifiedSubgraphs(q.data.version?.subgraphs),
    };
  return asked && !q.error
    ? { state: "loading" }
    : { state: "known", subgraphs: [] };
}

/** The warning itself, for a confirmation's body: nothing when all are verified. */
export function UnverifiedWarning({ unverified }: { unverified: Unverified }) {
  if (unverified.state === "loading")
    return (
      <p className="on-muted" role="status">
        Checking its subgraphs…
      </p>
    );
  const list = unverified.subgraphs;
  if (!list.length) return null;
  return (
    <div
      className="on-card is-muted on-unverified"
      role="note"
      aria-label="Unverified subgraphs"
    >
      <span className="on-card-icon" aria-hidden>
        <ShieldAlert size={16} />
      </span>
      <div className="on-card-text">
        <strong>
          {list.length === 1
            ? `${list[0]!.name} isn’t verified`
            : `${list.length} subgraphs aren’t verified`}
        </strong>
        <ul className="on-unverified-list">
          {list.map((s) => (
            <li key={s.name}>
              <span className="hf-mono">{s.name}</span>{" "}
              <Tag>{SUBGRAPH_STATUS_WORDS[s.status.state]}</Tag>
            </li>
          ))}
        </ul>
        <p>
          You can make it current anyway. To verify{" "}
          {list.length === 1 ? "it" : "them"}, check{" "}
          {list.length === 1 ? "it" : "each"} on the version’s Subgraphs tab and
          mark it verified.
        </p>
      </div>
    </div>
  );
}

/**
 * A confirmation that lists a version's unverified subgraphs, for a site
 * that makes a version current with one click.
 */
export function MakeCurrentConfirm({
  title,
  confirmLabel = "Make current",
  unverified,
  onConfirm,
  onCancel,
}: {
  title: string;
  confirmLabel?: string;
  unverified: Unverified;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <ConfirmDialog
      title={title}
      confirmLabel={confirmLabel}
      onConfirm={onConfirm}
      onCancel={onCancel}
    >
      <UnverifiedWarning unverified={unverified} />
    </ConfirmDialog>
  );
}

/**
 * A one-click Make current that first reads the version's subgraphs: with
 * none unverified it runs at once, else it asks through MakeCurrentConfirm.
 * `checking` is true while the version is read after a click (its button
 * shows pending); `dialog` goes beside the button.
 *
 * @example
 * const confirm = useMakeCurrentConfirm(versionId, "Make version 5 current?");
 * <Button pending={pending || confirm.checking} onClick={() => confirm.ask(run)} />
 */
export function useMakeCurrentConfirm(
  versionId: string,
  title: string,
  confirmLabel?: string,
) {
  const [asking, setAsking] = useState<null | { run: () => unknown }>(null);
  const unverified = useUnverifiedSubgraphs(versionId, asking !== null);
  const nothingToSay =
    unverified.state === "known" && !unverified.subgraphs.length;
  useEffect(() => {
    if (!asking || !nothingToSay) return;
    setAsking(null);
    void asking.run();
  }, [asking, nothingToSay]);
  return {
    ask: (run: () => unknown) => setAsking({ run }),
    checking: asking !== null && unverified.state === "loading",
    dialog: asking && unverified.state === "known" && !nothingToSay && (
      <MakeCurrentConfirm
        title={title}
        confirmLabel={confirmLabel}
        unverified={unverified}
        onConfirm={() => {
          setAsking(null);
          void asking.run();
        }}
        onCancel={() => setAsking(null)}
      />
    ),
  };
}
