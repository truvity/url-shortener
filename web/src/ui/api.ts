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

/** A refusal the SERVICE wrote, not one this file invented. */
async function refusal(response: Response): Promise<never> {
  let detail = `${response.status}`;
  try {
    const body = (await response.json()) as { error?: string };
    if (body.error) detail = body.error;
  } catch {
    // A non-JSON body is not worth a second failure on top of the first.
  }
  throw new Error(detail);
}

/**
 * Sent with every call that changes something. A sign-in proxy in front of the
 * page may refuse a state-changing request without it, as a defence against
 * cross-site request forgery: another origin cannot set it without a preflight
 * this server never answers.
 */
const CHANGE = { "x-requested-with": "XMLHttpRequest" } as const;

export async function listUrls(signal?: AbortSignal): Promise<UrlInfo[]> {
  const response = await fetch("/api/urls", { signal });
  if (!response.ok) return refusal(response);
  const body = (await response.json()) as { urls: UrlInfo[] };
  return body.urls;
}

export async function createUrl(longUrl: string, key?: string): Promise<UrlInfo> {
  const response = await fetch("/api/urls", {
    method: "POST",
    headers: { ...CHANGE, "content-type": "application/json" },
    body: JSON.stringify({ longUrl, key: key ?? "" }),
  });
  if (!response.ok) return refusal(response);
  return (await response.json()) as UrlInfo;
}

export async function deleteUrl(key: string): Promise<void> {
  const response = await fetch(`/api/urls/${encodeURIComponent(key)}`, {
    method: "DELETE",
    headers: CHANGE,
  });
  if (!response.ok) await refusal(response);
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
