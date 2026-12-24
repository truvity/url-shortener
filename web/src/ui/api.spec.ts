import { afterEach, describe, expect, it, vi } from "vitest";
import { createUrl, deleteQuota, deleteUrl, getQuota, listUrls, localToIsoUtc, setQuota } from "./api.ts";

function answer(body: unknown, init: { status?: number } = {}): Response {
  return new Response(JSON.stringify(body), {
    status: init.status ?? 200,
    headers: { "content-type": "application/json" },
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("the page's view of the back end", () => {
  it("asks this server, never the service that owns the table", async () => {
    const fetched: string[] = [];
    vi.stubGlobal("fetch", (input: string) => {
      fetched.push(String(input));
      return Promise.resolve(answer({ urls: [] }));
    });

    await listUrls();

    // Relative, so it goes to whatever served the page. An absolute
    // address here would be this front end claiming to know where the
    // service lives, which is the seam the example exists to keep shut.
    expect(fetched).toEqual(["/api/urls"]);
  });

  it("carries the SERVICE's refusal, not a generic one", async () => {
    vi.stubGlobal("fetch", () =>
      Promise.resolve(answer({ error: "that key is already taken" }, { status: 400 })),
    );

    // The message a caller sees has to be the one the service wrote. A
    // client that replaced it with "request failed" would leave the user
    // with nothing to act on and the operator with nothing to search for.
    await expect(createUrl("https://example.test")).rejects.toThrow("that key is already taken");
  });

  it("does not turn an unreadable body into a second failure", async () => {
    vi.stubGlobal("fetch", () => Promise.resolve(new Response("<html>gateway</html>", { status: 502 })));

    // A proxy answering HTML is a real case, and JSON.parse throwing
    // inside the error path would replace a 502 with a parse error that
    // names nothing.
    await expect(listUrls()).rejects.toThrow("502");
  });

  it("escapes the key it puts in a path", async () => {
    const fetched: string[] = [];
    vi.stubGlobal("fetch", (input: string) => {
      fetched.push(String(input));
      return Promise.resolve(new Response(null, { status: 204 }));
    });

    await deleteUrl("a/b?c");

    // Unescaped, `a/b?c` is a different route and a query string: the
    // request succeeds against the wrong thing, which is worse than
    // failing.
    expect(fetched).toEqual(["/api/urls/a%2Fb%3Fc"]);
  });
});

describe("a call that changes something", () => {
  it("says it comes from the page, so a sign-in proxy does not refuse it", async () => {
    const headers: unknown[] = [];
    vi.stubGlobal("fetch", (_input: string, init?: RequestInit) => {
      headers.push(new Headers(init?.headers).get("x-requested-with"));
      return Promise.resolve(answer({ limit: null }));
    });

    await createUrl("https://example.test");
    await deleteUrl("abc12345");
    await setQuota("m", 1);
    await deleteQuota("m");

    expect(headers).toEqual(Array(4).fill("XMLHttpRequest"));
  });
});

describe("the page's view of the admin limit", () => {
  type Seen = { url: string; init?: RequestInit };

  function capture(reply: () => Response): Seen[] {
    const seen: Seen[] = [];
    vi.stubGlobal("fetch", (input: string, init?: RequestInit) => {
      seen.push({ url: String(input), init });
      return Promise.resolve(reply());
    });
    return seen;
  }

  const meter = {
    meter: "url-shortener.links.created",
    period: "2026-12",
    used: 0,
    ceiling: 100,
    source: "default",
    mode: "admin",
    resetsAt: "2027-01-01T00:00:00.000Z",
    approximate: true,
    limit: null,
  };

  it("gets the limit from a relative URL with the default meter", async () => {
    const seen = capture(() => answer(meter));

    const got = await getQuota();

    expect(seen.map((s) => s.url)).toEqual(["/api/admin/quota"]);
    expect(seen[0]?.init?.method).toBeUndefined();
    expect(got.ceiling).toBe(100);
    expect(got.mode).toBe("admin");
  });

  it("escapes a named meter in the query", async () => {
    const seen = capture(() => answer(meter));

    await getQuota("a b&c");

    expect(seen.map((s) => s.url)).toEqual(["/api/admin/quota?meter=a%20b%26c"]);
  });

  it("puts the ceiling as JSON, without a valid-from when none is given", async () => {
    const seen = capture(() =>
      answer({ limit: { ceiling: 5, validFrom: null, updatedAt: "2026-12-12T00:00:00.000Z" } }),
    );

    const limit = await setQuota("url-shortener.links.created", 5);

    expect(seen[0]?.url).toBe("/api/admin/quota");
    expect(seen[0]?.init?.method).toBe("PUT");
    expect(seen[0]?.init?.headers).toEqual({
      "x-requested-with": "XMLHttpRequest",
      "content-type": "application/json",
    });
    expect(JSON.parse(String(seen[0]?.init?.body))).toEqual({
      meter: "url-shortener.links.created",
      ceiling: 5,
    });
    expect(limit?.ceiling).toBe(5);
  });

  it("puts a valid-from as the ISO text it was given", async () => {
    const seen = capture(() => answer({ limit: null }));

    await setQuota("m", 0, "2027-01-01T00:00:00.000Z");

    expect(JSON.parse(String(seen[0]?.init?.body))).toEqual({
      meter: "m",
      ceiling: 0,
      validFrom: "2027-01-01T00:00:00.000Z",
    });
  });

  it("sends the largest safe integer exactly", async () => {
    const seen = capture(() => answer({ limit: null }));

    await setQuota("m", Number.MAX_SAFE_INTEGER);

    expect(JSON.parse(String(seen[0]?.init?.body)).ceiling).toBe(Number.MAX_SAFE_INTEGER);
  });

  it("deletes by meter in the query, with no body", async () => {
    const seen = capture(() => new Response(null, { status: 204 }));

    await deleteQuota("url-shortener.links.created");

    expect(seen[0]?.url).toBe("/api/admin/quota?meter=url-shortener.links.created");
    expect(seen[0]?.init?.method).toBe("DELETE");
    expect(seen[0]?.init?.body).toBeUndefined();
  });

  it("says plainly that the caller is not authorised, whichever call it was", async () => {
    capture(() => answer({ error: "forbidden" }, { status: 403 }));

    await expect(getQuota()).rejects.toThrow("not authorised for admin");
    await expect(setQuota("m", 1)).rejects.toThrow("not authorised for admin");
    await expect(deleteQuota("m")).rejects.toThrow("not authorised for admin");
  });

  it("says quota is off when the service says limits are not enabled", async () => {
    capture(() => answer({ error: "limits are not enabled" }, { status: 404 }));

    await expect(getQuota()).rejects.toThrow("limits are not enabled: quota is off");
  });

  it("carries the service's refusal of a bad value", async () => {
    capture(() => answer({ error: "ceiling must be an integer from 0 to 2^53-1" }, { status: 400 }));

    await expect(setQuota("m", 1)).rejects.toThrow("ceiling must be an integer from 0 to 2^53-1");
  });

  it("does not turn an unreadable body into a second failure", async () => {
    capture(() => new Response("<html>gateway</html>", { status: 502 }));

    await expect(getQuota()).rejects.toThrow("502");
    await expect(deleteQuota("m")).rejects.toThrow("502");
  });
});

describe("a datetime-local value as the instant the endpoint takes", () => {
  it("is empty for no input and for unreadable input", () => {
    expect(localToIsoUtc("")).toBeUndefined();
    expect(localToIsoUtc("not a time")).toBeUndefined();
  });

  it("is an ISO 8601 UTC instant", () => {
    const iso = localToIsoUtc("2027-01-01T00:00");
    expect(iso).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/);
    // Local wall time, so the instant is whatever that wall time is here.
    expect(iso).toBe(new Date(2027, 0, 1, 0, 0).toISOString());
  });
});
