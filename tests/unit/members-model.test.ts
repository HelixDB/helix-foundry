import { describe, expect, it } from "vitest";
import {
  aRole,
  givableRoles,
  lowers,
  memberActions,
  type Person,
} from "@/web/areas/workspace/members-model";

// Who may change whom in Settings › Members, as the WFE (hosted) and a team
// install's directory decide.

const hosted = { owners: 2, team: false },
  team = { owners: 2, team: true };
const person = (role: Person["role"], more: Partial<Person> = {}): Person => ({
  role,
  self: false,
  ...more,
});

describe("givableRoles", () => {
  it("gives owners every role, admins admin and member, members none", () => {
    expect(givableRoles("owner")).toEqual(["member", "admin", "owner"]);
    expect(givableRoles("admin")).toEqual(["member", "admin"]);
    expect(givableRoles("member")).toEqual([]);
  });
});

describe("memberActions", () => {
  const all = ["member", "admin", "owner"],
    some = ["member", "admin"];
  it.each([
    ["owner", "owner", { kind: "manage", roles: all, remove: true }],
    ["owner", "admin", { kind: "manage", roles: all, remove: true }],
    ["owner", "member", { kind: "manage", roles: all, remove: true }],
    ["admin", "admin", { kind: "manage", roles: some, remove: true }],
    ["admin", "member", { kind: "manage", roles: some, remove: true }],
    [
      "admin",
      "owner",
      {
        kind: "manage",
        roles: [],
        remove: false,
        why: "Only an owner changes or removes an owner.",
      },
    ],
    ["member", "member", { kind: "none" }],
    ["member", "owner", { kind: "none" }],
  ] as const)("lets an %s act on a %s: %o", (mine, theirs, actions) => {
    expect(memberActions(mine, person(theirs), hosted)).toEqual(actions);
    expect(memberActions(mine, person(theirs), team)).toEqual(actions);
  });

  it("lets people change and remove themselves hosted, never in a team install", () => {
    for (const mine of ["owner", "admin"] as const) {
      expect(
        memberActions(mine, person(mine, { self: true }), hosted),
      ).toEqual({ kind: "manage", roles: givableRoles(mine), remove: true });
      expect(memberActions(mine, person(mine, { self: true }), team)).toEqual({
        kind: "none",
      });
    }
    expect(
      memberActions("member", person("member", { self: true }), hosted),
    ).toEqual({ kind: "none" });
  });

  it("keeps the last owner", () => {
    const only = { ...hosted, owners: 1 };
    expect(memberActions("owner", person("owner", { self: true }), only)).toEqual(
      {
        kind: "manage",
        roles: [],
        remove: false,
        why: "You’re the only owner: make someone else an owner first.",
      },
    );
    // Not knowing how many there are, the page leaves it to the API.
    expect(
      memberActions("owner", person("owner", { self: true }), {
        team: false,
      }),
    ).toMatchObject({ roles: givableRoles("owner"), remove: true });
    // A team install's own row stays read-only before that.
    expect(
      memberActions("owner", person("owner", { self: true }), {
        ...team,
        owners: 1,
      }),
    ).toEqual({ kind: "none" });
  });

  it("leaves removal to the directory that manages someone", () => {
    expect(
      memberActions(
        "owner",
        person("member", { directory: { by: "Okta", role: false } }),
        hosted,
      ),
    ).toEqual({
      kind: "manage",
      roles: givableRoles("owner"),
      remove: false,
      why: "Managed by Okta: they’re removed there.",
    });
    expect(
      memberActions(
        "admin",
        person("admin", { directory: { by: "Okta", role: true } }),
        hosted,
      ),
    ).toEqual({
      kind: "manage",
      roles: [],
      remove: false,
      why: "Managed by Okta: your Okta groups set their role, and they’re removed there.",
    });
    expect(
      memberActions(
        "owner",
        person("member", { directory: { by: "your directory", role: true } }),
        hosted,
      ),
    ).toMatchObject({
      why: "Managed by your directory: your directory’s groups set their role, and they’re removed there.",
    });
    // An admin is told about the owner first, as the page can't act at all.
    expect(
      memberActions(
        "admin",
        person("owner", { directory: { by: "Okta", role: false } }),
        hosted,
      ),
    ).toMatchObject({ why: "Only an owner changes or removes an owner." });
  });
});

describe("lowers", () => {
  it("says whether a role gives up rights", () => {
    expect(lowers("owner", "admin")).toBe(true);
    expect(lowers("owner", "member")).toBe(true);
    expect(lowers("admin", "member")).toBe(true);
    expect(lowers("admin", "owner")).toBe(false);
    expect(lowers("member", "admin")).toBe(false);
    expect(lowers("admin", "admin")).toBe(false);
  });
});

it("says a role in a sentence", () => {
  expect([aRole("owner"), aRole("admin"), aRole("member")]).toEqual([
    "an owner",
    "an admin",
    "a member",
  ]);
});
