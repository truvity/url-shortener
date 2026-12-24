import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";

import { createUrl, deleteUrl, listUrls, type UrlInfo } from "./api.ts";
import { CreatedNotice } from "./CreatedNotice.tsx";
import { newestFirst, PROBE_TARGET, shortUrl, visibleRows } from "./links.ts";

const link = (key: string, createdAt: string | null, longUrl = `https://example.com/${key}`): UrlInfo => ({
  key,
  longUrl,
  clicks: 0,
  createdAt,
  deleted: false,
});

const keys = (urls: UrlInfo[]) => urls.map((u) => u.key);

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("the list", () => {
  const urls = [
    link("old", "2026-01-01T00:00:00.000Z"),
    link("none", null),
    link("new", "2026-02-01T00:00:00.000Z"),
    link("probe", "2026-03-01T00:00:00.000Z", `${PROBE_TARGET}abc`),
  ];

  it("is newest first, with no creation time last", () => {
    expect(keys(newestFirst(urls))).toEqual(["probe", "new", "old", "none"]);
  });

  it("hides probe links until asked, and filters", () => {
    expect(keys(visibleRows(urls, "", false))).toEqual(["new", "old", "none"]);
    expect(keys(visibleRows(urls, "", true))).toEqual(["probe", "new", "old", "none"]);
    expect(keys(visibleRows(urls, "NEW", false))).toEqual(["new"]);
  });

  it("asks for live links only when told to, and says when there are more", async () => {
    const fetched: string[] = [];
    vi.stubGlobal("fetch", (input: string) => {
      fetched.push(input);
      return Promise.resolve(new Response(JSON.stringify({ urls: [], nextPageToken: "abc" })));
    });

    expect(await listUrls(undefined, true)).toEqual({ urls: [], more: true });
    expect(fetched).toEqual(["/api/urls?liveOnly=true"]);
  });
});

describe("the notice after a create", () => {
  it("names the absolute short link and offers to copy it", () => {
    const url = shortUrl("abc12345", "https://short.example");
    expect(url).toBe("https://short.example/r/abc12345");

    const html = renderToStaticMarkup(<CreatedNotice url={url} onClose={() => undefined} />);
    expect(html).toContain(`href="${url}"`);
    expect(html).toContain("Copy");
    expect(html).toContain("Dismiss");
  });
});

describe("an answer that is not the service's", () => {
  const stub = (body: string | null, status: number, type = "text/html") =>
    vi.stubGlobal("fetch", () =>
      Promise.resolve(new Response(body, { status, headers: { "content-type": type } })),
    );

  it.each([
    [401, "session has ended"],
    [403, "refused (403)"],
  ])("explains a %s", async (status, said) => {
    stub("<html></html>", status);
    await expect(listUrls()).rejects.toThrow(said);
    await expect(createUrl("https://example.test")).rejects.toThrow(said);
  });

  it("explains a page where data should be", async () => {
    stub("<html></html>", 200);
    await expect(listUrls()).rejects.toThrow("a page instead of data");
    await expect(createUrl("https://example.test")).rejects.toThrow("a page instead of data");
    await expect(deleteUrl("abc12345")).rejects.toThrow("a page instead of data");
  });

  it("explains no answer at all", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    await expect(createUrl("https://example.test")).rejects.toThrow("No answer from the server");
  });
});
