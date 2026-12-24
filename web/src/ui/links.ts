/** What the page does with the list, kept apart from the page so it is testable. */
import type { UrlInfo } from "./api.ts";

/**
 * What the chart's synthetic traffic shortens: `https://example.com/` and the
 * prober's `keyPrefix` at its default. An install that sets another prefix
 * sees those rows until they expire, ten minutes after they are made.
 */
export const PROBE_TARGET = "https://example.com/probe-";

/** Newest first; an entry with no creation time goes last. */
export function newestFirst(urls: readonly UrlInfo[]): UrlInfo[] {
  const at = (u: UrlInfo): number => (u.createdAt ? Date.parse(u.createdAt) : Number.NEGATIVE_INFINITY);
  return [...urls].sort((a, b) => (at(a) === at(b) ? 0 : at(a) > at(b) ? -1 : 1));
}

export function visibleRows(urls: readonly UrlInfo[], filter: string, showProbes: boolean): UrlInfo[] {
  const needle = filter.toLowerCase();
  return newestFirst(urls).filter(
    (u) =>
      (showProbes || !u.longUrl.startsWith(PROBE_TARGET)) &&
      (!needle || `${u.key} ${u.longUrl}`.toLowerCase().includes(needle)),
  );
}

/** The absolute address of a short link, on the host that served the page. */
export function shortUrl(key: string, origin: string): string {
  return new URL(`/r/${encodeURIComponent(key)}`, origin).href;
}
