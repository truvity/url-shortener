/**
 * Who the sign-in in front of this page says is here, for DISPLAY only.
 *
 * Off unless the server writes an `account-config` data block into the page,
 * which it does only when `account` is configured: whether anything
 * authenticates in front is the platform's decision, so this page is told or
 * stays silent. Nothing here grants or refuses anything, and nothing about the
 * person is logged, stored or reported to telemetry.
 */

/**
 * A path on this page's own origin: segments of unreserved characters. It has
 * no scheme, no `//`, no backslash, no query and no fragment. The same pattern
 * is in schemas/web.json, where the server's configuration is checked.
 */
export const SAME_ORIGIN_PATH = /^(\/[A-Za-z0-9._~-]+)+\/?$/;

export interface AccountConfig {
  whoamiPath: string;
  signOutPath: string;
}

export interface Person {
  /** The name, else the e-mail address; empty when the answer has neither. */
  label: string;
  /** The e-mail address, when `label` is a name; empty when there is none to add. */
  email: string;
}

function isSameOriginPath(value: unknown): value is string {
  return typeof value === "string" && SAME_ORIGIN_PATH.test(value);
}

/** Parses the text of the config element. Anything unusable is "off", never an exception. */
export function parseAccountConfig(text: string | null | undefined): AccountConfig | undefined {
  if (!text) return undefined;
  try {
    const { whoamiPath, signOutPath } = JSON.parse(text) as Partial<AccountConfig>;
    if (!isSameOriginPath(whoamiPath) || !isSameOriginPath(signOutPath)) return undefined;
    return { whoamiPath, signOutPath };
  } catch {
    return undefined;
  }
}

/** The config the server embedded in this document, if any. */
export function readAccountConfig(
  doc: Pick<Document, "getElementById"> = document,
): AccountConfig | undefined {
  return parseAccountConfig(doc.getElementById("account-config")?.textContent);
}

function optionalText(value: unknown): value is string | undefined {
  return value === undefined || typeof value === "string";
}

/**
 * Asks who is signed in. Undefined for anything but a well-formed answer: a 401,
 * another status, a redirect, a network failure or a body of another shape.
 * Silently, because a message here would be one more place identity could go.
 */
export async function fetchPerson(whoamiPath: string, signal?: AbortSignal): Promise<Person | undefined> {
  try {
    const response = await fetch(whoamiPath, {
      credentials: "same-origin",
      headers: { accept: "application/json" },
      cache: "no-store",
      redirect: "error",
      signal,
    });
    if (!response.ok) return undefined;
    const body = (await response.json()) as { sub?: unknown; name?: unknown; email?: unknown } | null;
    if (typeof body?.sub !== "string" || body.sub === "") return undefined;
    const { name, email } = body;
    if (!optionalText(name) || !optionalText(email)) return undefined;
    const shownName = name?.trim() ?? "";
    const shownEmail = email?.trim() ?? "";
    if (shownName === "" || shownName === shownEmail) return { label: shownEmail, email: "" };
    return { label: shownName, email: shownEmail };
  } catch {
    return undefined;
  }
}
