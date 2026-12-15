import { describe, expect, it } from "vitest";
import {
  aRole,
  givableRoles,
  memberActions,
} from "@/web/areas/workspace/members-model";

// Who may change whom in a team install's Members, as its API decides.

describe("givableRoles", () => {
  it("gives owners every role, admins admin and member, members none", () => {
    expect(givableRoles("owner")).toEqual(["member", "admin", "owner"]);
    expect(givableRoles("admin")).toEqual(["member", "admin"]);
    expect(givableRoles("member")).toEqual([]);
  });
});

describe("memberActions", () => {
  it.each([
    ["owner", "owner", { roles: ["member", "admin", "owner"], remove: true }],
    ["owner", "member", { roles: ["member", "admin", "owner"], remove: true }],
    ["admin", "admin", { roles: ["member", "admin"], remove: true }],
    ["admin", "member", { roles: ["member", "admin"], remove: true }],
    ["admin", "owner", { roles: [], remove: false }],
    ["member", "member", { roles: [], remove: false }],
  ] as const)("lets an %s change a %s: %o", (mine, theirs, actions) => {
    expect(memberActions(mine, theirs, false)).toEqual(actions);
  });

  it("lets no one change or remove themselves", () => {
    expect(memberActions("owner", "owner", true)).toEqual({
      roles: [],
      remove: false,
    });
  });
});

it("says a role in a sentence", () => {
  expect([aRole("owner"), aRole("admin"), aRole("member")]).toEqual([
    "an owner",
    "an admin",
    "a member",
  ]);
});
