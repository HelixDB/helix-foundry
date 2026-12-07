import { inflateSync } from "node:zlib";
import { describe, expect, it } from "vitest";
import {
  TEAMS_RSC,
  crc32,
  isClientId,
  teamsManifest,
  teamsPackage,
} from "../../src/web/areas/data/teams-package";

const CLIENT = "00000000-0000-0000-0000-00000000000A";

/** The files of a stored zip, read by its central directory. */
function unzip(zip: Uint8Array): Map<string, Uint8Array> {
  const v = new DataView(zip.buffer, zip.byteOffset, zip.byteLength);
  const end = zip.length - 22;
  expect(v.getUint32(end, true)).toBe(0x06054b50);
  const count = v.getUint16(end + 10, true);
  let at = v.getUint32(end + 16, true);
  const files = new Map<string, Uint8Array>();
  for (let i = 0; i < count; i++) {
    expect(v.getUint32(at, true)).toBe(0x02014b50);
    expect(v.getUint16(at + 10, true)).toBe(0); // stored
    const crc = v.getUint32(at + 16, true),
      size = v.getUint32(at + 20, true),
      nameLength = v.getUint16(at + 28, true),
      local = v.getUint32(at + 42, true);
    const name = new TextDecoder().decode(
      zip.subarray(at + 46, at + 46 + nameLength),
    );
    expect(v.getUint32(local, true)).toBe(0x04034b50);
    const start = local + 30 + v.getUint16(local + 26, true);
    const data = zip.subarray(start, start + size);
    expect(crc32(data)).toBe(crc);
    files.set(name, data);
    at += 46 + nameLength;
  }
  return files;
}

/** A PNG's size and pixels, its chunks' CRCs checked. */
function readPng(png: Uint8Array) {
  expect([...png.subarray(0, 8)]).toEqual([
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
  ]);
  const v = new DataView(png.buffer, png.byteOffset, png.byteLength);
  let at = 8,
    width = 0,
    height = 0;
  const idat: Uint8Array[] = [];
  for (;;) {
    const length = v.getUint32(at),
      type = new TextDecoder().decode(png.subarray(at + 4, at + 8));
    expect(crc32(png.subarray(at + 4, at + 8 + length))).toBe(
      v.getUint32(at + 8 + length),
    );
    if (type === "IHDR") {
      width = v.getUint32(at + 8);
      height = v.getUint32(at + 12);
      expect([...png.subarray(at + 16, at + 21)]).toEqual([8, 6, 0, 0, 0]);
    }
    if (type === "IDAT") idat.push(png.subarray(at + 8, at + 8 + length));
    if (type === "IEND") break;
    at += 12 + length;
  }
  const raw = inflateSync(Buffer.concat(idat));
  expect(raw.length).toBe(height * (width * 4 + 1));
  const pixel = (x: number, y: number) => [
    ...raw.subarray(y * (width * 4 + 1) + 1 + x * 4).subarray(0, 4),
  ];
  return { width, height, pixel };
}

describe("the Teams package", () => {
  it("names the app registration and asks for the RSC permissions alone", () => {
    const m = teamsManifest(` ${CLIENT} `);
    expect(m.manifestVersion).toBe("1.25");
    expect(m.$schema).toBe(
      "https://developer.microsoft.com/json-schemas/teams/v1.25/MicrosoftTeams.schema.json",
    );
    expect(m.id).toBe(CLIENT.toLowerCase());
    expect(m.webApplicationInfo.id).toBe(CLIENT.toLowerCase());
    expect(m.authorization.permissions.resourceSpecific).toEqual(
      TEAMS_RSC.map((name) => ({ name, type: "Application" })),
    );
    expect(TEAMS_RSC).toEqual([
      "ChannelMessage.Read.Group",
      "ChannelSettings.Read.Group",
      "TeamSettings.Read.Group",
      "TeamMember.Read.Group",
      "ChannelMember.Read.Group",
    ]);
    expect(m.supportsChannelFeatures).toBe("tier1");
    // The schema's limits: a short name of 30, descriptions of 80 and 4,000,
    // a developer name of 32, and a #rrggbb accent.
    expect(m.name.short.length).toBeLessThanOrEqual(30);
    expect(m.description.short.length).toBeLessThanOrEqual(80);
    expect(m.description.full.length).toBeLessThanOrEqual(4000);
    expect(m.developer.name.length).toBeLessThanOrEqual(32);
    expect(m.accentColor).toMatch(/^#[0-9A-F]{6}$/);
    // Nothing but the permissions: no bot, tab or extension.
    expect(Object.keys(m).sort()).toEqual([
      "$schema",
      "accentColor",
      "authorization",
      "description",
      "developer",
      "icons",
      "id",
      "manifestVersion",
      "name",
      "supportsChannelFeatures",
      "version",
      "webApplicationInfo",
    ]);
  });

  it("refuses a client ID that is no GUID", () => {
    expect(isClientId(CLIENT)).toBe(true);
    expect(isClientId("")).toBe(false);
    expect(isClientId("my-app")).toBe(false);
    expect(() => teamsManifest("my-app")).toThrow(
      '"my-app" is not an application (client) ID',
    );
    expect(() => teamsPackage("")).toThrow();
  });

  it("zips the manifest and its two icons, the same bytes every time", () => {
    const zip = teamsPackage(CLIENT);
    expect(teamsPackage(CLIENT)).toEqual(zip);
    const files = unzip(zip);
    expect([...files.keys()]).toEqual([
      "manifest.json",
      "color.png",
      "outline.png",
    ]);
    expect(
      JSON.parse(new TextDecoder().decode(files.get("manifest.json"))),
    ).toEqual(teamsManifest(CLIENT));
    const color = readPng(files.get("color.png")!);
    expect([color.width, color.height]).toEqual([192, 192]);
    // Opaque: the accent in a corner, white in the middle.
    expect(color.pixel(0, 0)).toEqual([0x4b, 0x53, 0xbc, 255]);
    expect(color.pixel(96, 84)).toEqual([255, 255, 255, 255]);
    const outline = readPng(files.get("outline.png")!);
    expect([outline.width, outline.height]).toEqual([32, 32]);
    // White on transparent, as Teams asks of an outline icon.
    expect(outline.pixel(0, 0)).toEqual([0, 0, 0, 0]);
    expect(outline.pixel(16, 14)).toEqual([255, 255, 255, 255]);
    for (let y = 0; y < 32; y++)
      for (let x = 0; x < 32; x++)
        expect([[0, 0, 0, 0].join(), [255, 255, 255, 255].join()]).toContain(
          outline.pixel(x, y).join(),
        );
  });

  it("computes the CRC-32 zip and PNG use", () => {
    expect(crc32(new TextEncoder().encode("123456789"))).toBe(0xcbf43926);
    expect(crc32(new Uint8Array())).toBe(0);
  });
});
