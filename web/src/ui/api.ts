/**
 * The page's whole view of the back end.
 *
 * Every call goes to this server, which asks the service that owns the
 * table. The browser never reaches that service and this file holds no
 * address for it — the seam the example exists to show, kept visible by
 * there being nothing else here.
 */

export interface UrlInfo {
  key: string;
  longUrl: string;
  clicks: number;
  createdAt: string | null;
  deleted: boolean;
}

const SIGN_IN_AGAIN = "Reload the page and sign in again.";

/** A refusal the SERVICE wrote, not one this file invented. */
async function refusal(response: Response): Promise<never> {
  let message = "";
  try {
    message = ((await response.json()) as { error?: string }).error ?? "";
  } catch {
    // A non-JSON body is not worth a second failure on top of the first.
  }
  const { status } = response;
  if (status === 401)
    throw new Error(`You are not signed in, or your session has ended (401). ${SIGN_IN_AGAIN}`);
  if (status === 403) {
    throw new Error(`The request was refused (403${message ? `: ${message}` : ""}). ${SIGN_IN_AGAIN}`);
  }
  throw new Error(message || `The server could not do that (${status}). Try again.`);
}

/** `fetch` that says something a person can act on when no answer arrives. */
async function send(input: string, init: RequestInit): Promise<Response> {
  try {
    return await fetch(input, init);
  } catch (error) {
    // A sign-in redirect to another origin ends here too: the browser does
    // not let the page see it.
    if (error instanceof TypeError) {
      throw new Error(
        "No answer from the server. Check your connection, or reload the page to sign in again.",
      );
    }
    throw error;
  }
}

/** The body of a success. Anything but JSON is usually a sign-in page. */
async function answered<T>(response: Response): Promise<T> {
  try {
    return (await response.json()) as T;
  } catch {
    throw new Error(`The server answered with a page instead of data. ${SIGN_IN_AGAIN}`);
  }
}

/**
 * Sent with every call that changes something. A sign-in proxy in front of the
 * page may refuse a state-changing request without it, as a defence against
 * cross-site request forgery: another origin cannot set it without a preflight
 * this server never answers.
 */
const CHANGE = { "x-requested-with": "XMLHttpRequest" } as const;

/** One page of links, newest first, and whether older ones were left out. */
export interface UrlPage {
  urls: UrlInfo[];
  more: boolean;
}

export async function listUrls(signal?: AbortSignal, liveOnly = false): Promise<UrlPage> {
  const response = await send(liveOnly ? "/api/urls?liveOnly=true" : "/api/urls", { signal });
  if (!response.ok) return refusal(response);
  const body = await answered<{ urls: UrlInfo[]; nextPageToken?: string }>(response);
  return { urls: body.urls, more: Boolean(body.nextPageToken) };
}

export async function createUrl(longUrl: string, key?: string): Promise<UrlInfo> {
  const response = await send("/api/urls", {
    method: "POST",
    headers: { ...CHANGE, "content-type": "application/json" },
    body: JSON.stringify({ longUrl, key: key ?? "" }),
  });
  if (!response.ok) return refusal(response);
  return answered<UrlInfo>(response);
}

export async function deleteUrl(key: string): Promise<void> {
  const response = await send(`/api/urls/${encodeURIComponent(key)}`, {
    method: "DELETE",
    headers: CHANGE,
  });
  if (!response.ok) await refusal(response);
  // A success has no body; a page here is a sign-in that answered instead.
  if (response.headers.get("content-type")?.startsWith("text/html")) {
    throw new Error(`The server answered with a page instead of data. ${SIGN_IN_AGAIN}`);
  }
}

/** The one meter there is today; the server answers for it when none is named. */
export const DEFAULT_METER = "url-shortener.links.created";

/** What the admin endpoint says about the customer's limit on one meter. */
export interface QuotaInfo {
  meter: string;
  period: string;
  /** APPROXIMATE, always: a counter serves admission, not billing. */
  used: number;
  ceiling: number;
  source: "default" | "stored" | "unknown";
  /** `admin` (nothing is counted, so `used` is 0) or `on`. */
  mode: string;
  resetsAt: string | null;
  approximate: boolean;
  limit: StoredLimit | null;
}

export interface StoredLimit {
  ceiling: number;
  validFrom: string | null;
  updatedAt: string | null;
}

/**
 * The refusal of an admin call. The server's own words for a 403 are a bare
 * "forbidden" and for a 404 "limits are not enabled"; a person needs to be
 * told what to do about each, so those two are put plainly and every other
 * refusal is the server's text, as for the links.
 */
async function quotaRefusal(response: Response): Promise<never> {
  if (response.status === 403) throw new Error("not authorised for admin");
  let message = "";
  try {
    message = ((await response.clone().json()) as { error?: string }).error ?? "";
  } catch {
    // Not JSON: the generic path below says the status.
  }
  if (response.status === 404 && message === "limits are not enabled") {
    throw new Error("limits are not enabled: quota is off for this installation");
  }
  return refusal(response);
}

export async function getQuota(meter?: string, signal?: AbortSignal): Promise<QuotaInfo> {
  const query = meter === undefined ? "" : `?meter=${encodeURIComponent(meter)}`;
  const response = await fetch(`/api/admin/quota${query}`, { signal });
  if (!response.ok) return quotaRefusal(response);
  return (await response.json()) as QuotaInfo;
}

/** `validFrom` is an ISO 8601 timestamp with a zone, or omitted for "now". */
export async function setQuota(
  meter: string,
  ceiling: number,
  validFrom?: string,
): Promise<StoredLimit | null> {
  const response = await fetch("/api/admin/quota", {
    method: "PUT",
    headers: { ...CHANGE, "content-type": "application/json" },
    body: JSON.stringify(validFrom === undefined ? { meter, ceiling } : { meter, ceiling, validFrom }),
  });
  if (!response.ok) return quotaRefusal(response);
  return ((await response.json()) as { limit: StoredLimit | null }).limit;
}

export async function deleteQuota(meter: string): Promise<void> {
  const response = await fetch(`/api/admin/quota?meter=${encodeURIComponent(meter)}`, {
    method: "DELETE",
    headers: CHANGE,
  });
  if (!response.ok) await quotaRefusal(response);
}

/**
 * The value of a `datetime-local` input (local wall time, no zone) as an ISO
 * 8601 UTC instant, which is what the endpoint accepts; undefined for empty
 * or unreadable input.
 */
export function localToIsoUtc(local: string): string | undefined {
  if (local === "") return undefined;
  const at = new Date(local);
  return Number.isNaN(at.getTime()) ? undefined : at.toISOString();
}
