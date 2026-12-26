import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { FileText, Folder, FolderPlus, Upload } from "lucide-react";
import { RefreshFailed, canManage, useWorkspace } from "../../ui";
import {
  Button,
  EmptyState,
  Page,
  PageHeader,
  SkeletonText,
  SourceLogo,
  Tag,
  cx,
  plural,
} from "../../kit";
import { paths } from "../../paths";
import { errorText } from "../../api";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { FORMAT_NAMES, readersText, setLabel } from "../documents/model";
import { SetDialog, useOntologyNames } from "../documents/sets";
import { connectorsQuery } from "./data-api";
import { setLimitNotice } from "./model";
import { useDataUpload } from "./upload";

// /data/documents: the workspace's document sets, those people made, then
// the connections' own ("Granola / Notes"), which their syncs write, each
// with what it holds and which ontologies read it. The section's panel
// lists each set's documents (./documents-tree.tsx). Owners and admins
// upload documents (Upload documents, or files dropped on a set people
// made or anywhere else on the page: ./upload.tsx) and make a set.

export function DocumentsPage() {
  const { id, role } = useWorkspace(),
    manage = canManage(role),
    name = useOntologyNames();
  const documents = useQuery(documentQueries.workspace(id)),
    sets = useQuery(documentSetQueries.list(id)),
    connectors = useQuery(connectorsQuery(id));
  const files = useDataUpload(),
    [creating, setCreating] = useState(false);
  // People's sets first; a connection's take no drop.
  const setList = [
      ...(sets.data || []).filter((s) => !s.connector),
      ...(sets.data || []).filter((s) => s.connector),
    ],
    docs = documents.data || [],
    documentCount = setList.reduce(
      (n, s) => n + (s.connector ? s.documents || 0 : 0),
      docs.length,
    );
  return (
    <Page>
      <div className="dt-page" {...files.surface}>
        <PageHeader
          breadcrumbs={[
            { label: "Connectors", to: paths.data() },
            { label: "Documents" },
          ]}
          title="Documents"
          subtitle="Files you upload and the documents your connections sync, in sets that ontologies read."
          meta={
            sets.data &&
            documents.data && (
              <>
                <span>{plural(documentCount, "document")}</span>
                <span>{plural(setList.length, "set")}</span>
              </>
            )
          }
          actions={
            manage && (
              <>
                <Button icon={FolderPlus} onClick={() => setCreating(true)}>
                  New set
                </Button>
                <Button
                  variant="primary"
                  icon={Upload}
                  disabled={!files.ready}
                  onClick={() => files.choose()}
                >
                  Upload documents
                </Button>
              </>
            )
          }
        />
        {files.chooser}
        {sets.data && <RefreshFailed query={sets} />}
        {files.list}
        {sets.isPending || documents.isPending ? (
          <SkeletonText lines={3} />
        ) : !sets.data || !documents.data ? (
          <EmptyState
            icon={FileText}
            title="Couldn’t load the documents"
            text={errorText(sets.error ?? documents.error)}
            action={
              <Button
                onClick={() => {
                  void sets.refetch();
                  void documents.refetch();
                }}
              >
                Retry
              </Button>
            }
          />
        ) : !setList.length ? (
          <EmptyState
            illustration="no-documents"
            title="No documents yet"
            text={
              manage
                ? `Upload ${FORMAT_NAMES} files, or drop them here.`
                : "An owner or admin can upload them."
            }
            className={cx(files.over === "documents" && "is-over")}
          />
        ) : (
          <ul
            className={cx("dt-sets", files.over === "documents" && "is-over")}
            aria-label="Document sets"
          >
            {setList.map((s) => {
              const label = setLabel(s),
                held =
                  s.documents ?? docs.filter((d) => d.setId === s.id).length,
                limit = setLimitNotice(s, held),
                readers = s.readBy || [],
                kind = connectors.data?.connectors?.find(
                  (c) => c.id === s.connector?.connectorId,
                )?.kind;
              return (
                <li
                  key={s.id}
                  aria-label={label}
                  className={cx(files.over === s.id && "is-over")}
                  {...(s.connector ? {} : files.onto(s.id))}
                >
                  {kind ? (
                    <SourceLogo source={kind} size={16} />
                  ) : (
                    <Folder size={16} className="dt-icon" aria-hidden />
                  )}
                  <span className="dt-set-text">
                    <strong>{label}</strong>
                    <span title={s.description || undefined}>
                      {plural(held, "document")} · {limit && `${limit} · `}
                      {readersText(label, readers, name)}
                      {s.description ? ` ${s.description}` : ""}
                    </span>
                  </span>
                  <Tag tone={readers.length ? "success" : "neutral"}>
                    {readers.length
                      ? `Read by ${readers.length === 1 ? name(readers[0]!.ontologyId) : plural(readers.length, "ontology", "ontologies")}`
                      : "Not read"}
                  </Tag>
                </li>
              );
            })}
          </ul>
        )}
        {creating && (
          <SetDialog
            sets={sets.data || []}
            onClose={() => setCreating(false)}
          />
        )}
      </div>
    </Page>
  );
}
