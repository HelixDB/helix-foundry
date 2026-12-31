import { isTrustedUrl } from "@/server/config";
import { SELF_HOSTED } from "@/shared/deployment";
import {
  SETUP_TOKEN,
  parsePreparedSetup,
  type PreparedSetupRead,
} from "@/shared/prepared-setup";

// Where the setups Helix prepared for companies are read from
// (src/shared/prepared-setup.ts): one JSON file each on Helix's public
// assets CDN, docs/foundry/setups/<token>.json. The CDN lists nothing, so a
// setup is as private as its link. Only the hosted site has them.

const ASSETS = "https://assets.helix-db.com";
const TIMEOUT_MS = 5000;

/**
 * The origin that serves the files (FOUNDRY_SETUPS_ORIGIN, else Helix's
 * assets), or null where there is none: a local or team build, or an origin
 * that isn't trusted (https, or http on loopback for the mock).
 *
 * @example
 * setupsOrigin({}, false); // "https://assets.helix-db.com"
 * setupsOrigin({}, true); // null
 * setupsOrigin({ FOUNDRY_SETUPS_ORIGIN: "http://example.com" }, false); // null
 */
export function setupsOrigin(
  env: Record<string, string | undefined> = process.env,
  selfHosted: boolean = SELF_HOSTED,
): string | null {
  if (selfHosted) return null;
  let url: URL;
  try {
    url = new URL(env.FOUNDRY_SETUPS_ORIGIN || ASSETS);
  } catch {
    return null;
  }
  return isTrustedUrl(url) && url.origin + "/" === url.href ? url.origin : null;
}

/** The setup at `token`. The CDN answers 403 for a file it doesn't hold. */
export async function readPreparedSetup(
  token: string,
  origin: string | null = setupsOrigin(),
): Promise<PreparedSetupRead> {
  if (!origin || !SETUP_TOKEN.test(token)) return { kind: "missing" };
  try {
    const res = await fetch(`${origin}/docs/foundry/setups/${token}.json`, {
      cache: "no-store",
      redirect: "error",
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    if (res.status === 403 || res.status === 404) return { kind: "missing" };
    const setup = res.ok ? parsePreparedSetup(await res.json()) : undefined;
    return setup ? { kind: "found", setup } : { kind: "failed" };
  } catch {
    return { kind: "failed" };
  }
}
