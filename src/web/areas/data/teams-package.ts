// The Teams package of a Microsoft 365 connection that reads Teams: a zip
// of manifest.json and its two icons, built in the browser from the app
// registration's client ID, which the customer uploads to Teams and adds to
// each team to read. Its manifest declares the resource-specific consent
// (RSC) application permissions microsoft365_teams.go reads a team under
// (the m365*RSC constants there) and nothing else: no bot, tab or message extension.
// Pure: the same client ID always gives the same bytes.

/** The RSC permissions the package declares, as Teams names them. */
export const TEAMS_RSC = [
  "ChannelMessage.Read.Group",
  "ChannelSettings.Read.Group",
  "TeamSettings.Read.Group",
  "TeamMember.Read.Group",
  "ChannelMember.Read.Group",
] as const;

/** The name the app has in Teams. */
export const TEAMS_APP_NAME = "Helix Foundry";

/** The package's file name, for the download. */
export const TEAMS_PACKAGE_FILE = "helix-foundry-teams.zip";

const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** Whether `clientId` is an application (client) ID a package can name. */
export function isClientId(clientId: string): boolean {
  return GUID.test(clientId.trim().toLowerCase());
}

/**
 * The package's manifest (schema 1.25): the app's id is the app
 * registration's, which webApplicationInfo names for RSC, and
 * supportsChannelFeatures lets it be added to private and shared channels.
 * Throws on a client ID that is no GUID.
 */
export function teamsManifest(clientId: string) {
  const id = clientId.trim().toLowerCase();
  if (!GUID.test(id))
    throw new Error(`"${clientId}" is not an application (client) ID`);
  return {
    $schema:
      "https://developer.microsoft.com/json-schemas/teams/v1.25/MicrosoftTeams.schema.json",
    manifestVersion: "1.25",
    version: "1.0.0",
    id,
    developer: {
      name: "Helix",
      websiteUrl: "https://foundry.helix-db.com",
      privacyUrl: "https://www.helix-db.com/privacy",
      termsOfUseUrl: "https://www.helix-db.com/terms",
    },
    name: { short: TEAMS_APP_NAME, full: `${TEAMS_APP_NAME} (read only)` },
    description: {
      short: "Lets Helix Foundry read this team's channels, read only.",
      full:
        "Adding this app to a team lets your organisation's Helix Foundry connection read the team's channels, " +
        "their messages and replies, and its members, through Microsoft Graph, under this app's resource-specific " +
        "consent. Add it to a private or shared channel to read that channel too. It posts nothing and has no " +
        "bot, tab or message extension.",
    },
    icons: { color: "color.png", outline: "outline.png" },
    accentColor: "#4B53BC",
    supportsChannelFeatures: "tier1",
    webApplicationInfo: { id, resource: `api://foundry.helix-db.com/${id}` },
    authorization: {
      permissions: {
        resourceSpecific: TEAMS_RSC.map((name) => ({
          name,
          type: "Application",
        })),
      },
    },
  };
}

/** The package: manifest.json, color.png (192×192) and outline.png (32×32). */
export function teamsPackage(clientId: string): Uint8Array {
  const manifest = new TextEncoder().encode(
    JSON.stringify(teamsManifest(clientId), null, 2) + "\n",
  );
  return zip([
    ["manifest.json", manifest],
    ["color.png", icon(192, false)],
    ["outline.png", icon(32, true)],
  ]);
}

// ------------------------------------------------------------------ icons

/**
 * A generic speech bubble, no one's mark: on the color icon white on the
 * accent, filling the middle; on the outline icon white on transparent, as
 * Teams asks of it.
 */
function icon(size: number, outline: boolean): Uint8Array {
  const rgba = new Uint8Array(size * size * 4);
  const s = size / 32; // the bubble is drawn on a 32-unit grid
  const inBubble = (x: number, y: number) => {
    const u = x / s,
      v = y / s;
    // A rounded rectangle 6..26 × 7..21 with corners of 4, and a tail
    // down to (10, 26) from its lower left.
    const cx = Math.min(Math.max(u, 10), 22),
      cy = Math.min(Math.max(v, 11), 17);
    const body = (u - cx) ** 2 + (v - cy) ** 2 <= 16;
    const tail = v >= 20 && v <= 26 && u >= 9 && u <= 15 - (v - 20);
    return body || tail;
  };
  for (let y = 0; y < size; y++)
    for (let x = 0; x < size; x++) {
      const o = (y * size + x) * 4,
        on = inBubble(x + 0.5, y + 0.5);
      if (outline) {
        rgba.set(on ? [255, 255, 255, 255] : [0, 0, 0, 0], o);
      } else {
        rgba.set(on ? [255, 255, 255, 255] : [0x4b, 0x53, 0xbc, 255], o);
      }
    }
  return png(size, size, rgba);
}

/** An RGBA PNG, its pixel data in stored (uncompressed) deflate blocks. */
function png(width: number, height: number, rgba: Uint8Array): Uint8Array {
  const raw = new Uint8Array(height * (width * 4 + 1));
  for (let y = 0; y < height; y++) {
    raw[y * (width * 4 + 1)] = 0; // no filter
    raw.set(
      rgba.subarray(y * width * 4, (y + 1) * width * 4),
      y * (width * 4 + 1) + 1,
    );
  }
  const header = new Uint8Array(13);
  const h = new DataView(header.buffer);
  h.setUint32(0, width);
  h.setUint32(4, height);
  header.set([8, 6, 0, 0, 0], 8); // 8 bits, RGBA, deflate, no filter, no interlace
  return concat([
    new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk("IHDR", header),
    chunk("IDAT", zlibStored(raw)),
    chunk("IEND", new Uint8Array()),
  ]);
}

function chunk(type: string, data: Uint8Array): Uint8Array {
  const out = new Uint8Array(12 + data.length);
  const v = new DataView(out.buffer);
  v.setUint32(0, data.length);
  out.set(new TextEncoder().encode(type), 4);
  out.set(data, 8);
  v.setUint32(8 + data.length, crc32(out.subarray(4, 8 + data.length)));
  return out;
}

/** A zlib stream of `data` in stored blocks of at most 65,535 bytes. */
function zlibStored(data: Uint8Array): Uint8Array {
  const parts: Uint8Array[] = [new Uint8Array([0x78, 0x01])];
  for (let i = 0; i === 0 || i < data.length; i += 65535) {
    const block = data.subarray(i, i + 65535),
      head = new Uint8Array(5);
    head[0] = i + 65535 >= data.length ? 1 : 0;
    new DataView(head.buffer).setUint16(1, block.length, true);
    new DataView(head.buffer).setUint16(3, ~block.length & 0xffff, true);
    parts.push(head, block);
  }
  let a = 1,
    b = 0;
  for (const byte of data) {
    a = (a + byte) % 65521;
    b = (b + a) % 65521;
  }
  const adler = new Uint8Array(4);
  new DataView(adler.buffer).setUint32(0, ((b << 16) | a) >>> 0);
  parts.push(adler);
  return concat(parts);
}

// -------------------------------------------------------------------- zip

/** A zip of `files`, each stored, dated 1 January 1980, so it is the same every time. */
function zip(files: [name: string, data: Uint8Array][]): Uint8Array {
  const locals: Uint8Array[] = [],
    centrals: Uint8Array[] = [];
  let offset = 0;
  for (const [name, data] of files) {
    const n = new TextEncoder().encode(name),
      crc = crc32(data);
    const local = new Uint8Array(30 + n.length),
      l = new DataView(local.buffer);
    l.setUint32(0, 0x04034b50, true);
    l.setUint16(4, 20, true); // version needed
    l.setUint16(10, 0, true); // time
    l.setUint16(12, 0x21, true); // 1980-01-01
    l.setUint32(14, crc, true);
    l.setUint32(18, data.length, true);
    l.setUint32(22, data.length, true);
    l.setUint16(26, n.length, true);
    local.set(n, 30);
    const central = new Uint8Array(46 + n.length),
      c = new DataView(central.buffer);
    c.setUint32(0, 0x02014b50, true);
    c.setUint16(4, 20, true); // made by
    c.setUint16(6, 20, true); // needed
    c.setUint16(14, 0x21, true);
    c.setUint32(16, crc, true);
    c.setUint32(20, data.length, true);
    c.setUint32(24, data.length, true);
    c.setUint16(28, n.length, true);
    c.setUint32(42, offset, true);
    central.set(n, 46);
    locals.push(local, data);
    centrals.push(central);
    offset += local.length + data.length;
  }
  const directory = concat(centrals),
    end = new Uint8Array(22),
    e = new DataView(end.buffer);
  e.setUint32(0, 0x06054b50, true);
  e.setUint16(8, files.length, true);
  e.setUint16(10, files.length, true);
  e.setUint32(12, directory.length, true);
  e.setUint32(16, offset, true);
  return concat([...locals, directory, end]);
}

const CRC_TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});

/** The CRC-32 zip and PNG both use. */
export function crc32(data: Uint8Array): number {
  let c = 0xffffffff;
  for (const byte of data) c = CRC_TABLE[(c ^ byte) & 0xff]! ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function concat(parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}
