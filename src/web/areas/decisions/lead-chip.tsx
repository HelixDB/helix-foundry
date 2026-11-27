import "./goals.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Target } from "lucide-react";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { useOntology } from "../ontology/scope";
import { findingQueries, goalQueries } from "./api";

const SHORT = 48;

/**
 * "Open lead for ‹goal›" on an entity's page, one chip for each open lead
 * of a hunt that names the entity as its subject (found by `subject=`).
 * Nothing shows while there is none, or findings can't be read here. The
 * goal's text is untrusted: shown as text, cut short.
 */
export function LeadChips({ type, id }: { type: string; id: string }) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const leads = useQuery({
    ...findingQueries.list(ws, o, { kind: "lead", subject: { type, id } }),
    retry: false,
  });
  const goals = useQuery({
    ...goalQueries.list(ws, o),
    enabled: !!leads.data?.findings.length,
  });
  return (
    <>
      {(leads.data?.findings ?? []).flatMap((f) => {
        if (
          f.kind !== "lead" ||
          (f.base.status.kind !== "new" &&
            f.base.status.kind !== "acknowledged")
        )
          return [];
        const text = goals.data?.find((g) => g.id === f.goalId)?.text ?? "";
        return [
          <Link
            key={f.base.fingerprint}
            className="dg-chip-link"
            to={paths.finding(o, f.base.fingerprint)}
          >
            <Target size={13} aria-hidden />
            Open lead
            {text
              ? ` for ${text.length > SHORT ? text.slice(0, SHORT - 1) + "…" : text}`
              : ""}
          </Link>,
        ];
      })}
    </>
  );
}
