import {
  ANSWER_LENGTHS,
  canonicalLanguage,
  styleRefusal,
  trimInstruction,
} from "../../src/shared/answer-style";
import type {
  FoundryAnswerSettings,
  FoundryAnswerSettingsResponse,
  UpdateAnswerSettingsRequest,
} from "../../src/shared/wfe";
import { fail, now, ok, type MockRequest, type MockRoute } from "../http";
import { isReply, membership, onReset } from "../state";
import { roleLevel } from "./roles";
import { manages } from "./workspaces";

// A workspace's answer settings (GET and PATCH .../foundry/answer-settings),
// in memory, as the backend serves them (backend/server/api/answer_settings.go):
// every member and grantee reads them, only owners and admins change them,
// a PATCH writes the whole setting, checked in the backend's words
// (src/shared/answer-style.ts). A workspace that never saved reads as the
// defaults. The mock's agent doesn't write by them.

type Stored = Required<
  Pick<
    FoundryAnswerSettings,
    "language" | "length" | "instruction" | "compactWidgets" | "updatedByUserId"
  >
> & { updatedAt: string };

const settings = new Map<string, Stored>();
onReset(() => settings.clear());

const MANAGERS =
  "only the workspace's owners and admins change how its answers read";

function reply(req: MockRequest, canChange: boolean) {
  const s = settings.get(req.params.workspaceId!);
  return ok({
    settings: {
      language: s?.language ?? "",
      length: s?.length ?? "FOUNDRY_ANSWER_LENGTH_STANDARD",
      instruction: s?.instruction ?? "",
      compactWidgets: s?.compactWidgets ?? false,
      canChange,
      updatedByUserId: s?.updatedByUserId ?? "",
      updatedAt: s?.updatedAt ?? null,
    },
  } satisfies FoundryAnswerSettingsResponse);
}

export const answerSettingsRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/foundry/answer-settings",
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      return reply(
        req,
        !req.grantee && manages(m) && roleLevel(m, "settings") === "edit",
      );
    },
  },
  {
    method: "PATCH",
    path: "/v1/workspaces/{workspaceId}/foundry/answer-settings",
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      if (req.grantee || !manages(m))
        return fail("PERMISSION_DENIED", MANAGERS);
      const body = (req.body ?? {}) as Partial<UpdateAnswerSettingsRequest>;
      const raw = body.length ?? "FOUNDRY_ANSWER_LENGTH_UNSPECIFIED";
      const length =
        raw === "FOUNDRY_ANSWER_LENGTH_UNSPECIFIED"
          ? "FOUNDRY_ANSWER_LENGTH_STANDARD"
          : ANSWER_LENGTHS.find((l) => l === raw);
      if (!length)
        return fail(
          "INVALID_ARGUMENT",
          `length ${String(raw)} is none Foundry knows`,
        );
      const language = String(body.language ?? ""),
        instruction = String(body.instruction ?? ""),
        refusal = styleRefusal(language, instruction);
      if (refusal) return fail("INVALID_ARGUMENT", refusal);
      settings.set(m.workspaceId, {
        language: canonicalLanguage(language)!,
        length,
        instruction: trimInstruction(instruction),
        compactWidgets: !!body.compactWidgets,
        updatedByUserId: m.userId,
        updatedAt: now(),
      });
      return reply(req, true);
    },
  },
];
