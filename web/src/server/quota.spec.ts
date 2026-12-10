import { Code, ConnectError } from "@connectrpc/connect";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { afterEach, describe, expect, it } from "vitest";

import { serve } from "./main.ts";
import { quotaFailure } from "./quota.ts";
import type { urlsClient } from "./urls.ts";

const RESETS_AT = "2027-01-01T00:00:00Z";

// What the URL service's handler sends when a customer is at its ceiling.
function exhausted(
  meta: Record<string, string> = { "Quota-Http-Status": "402", "Quota-Resets-At": RESETS_AT },
) {
  return new ConnectError("the link quota for this period is used up", Code.ResourceExhausted, meta);
}

describe("quotaFailure", () => {
  it("answers 402 with the reset time when the quota says 402", () => {
    expect(quotaFailure(exhausted())).toEqual({
      status: 402,
      // Fri, 01 Jan 2027: the date the counter gave, copied, not worked out here.
      headers: { "retry-after": "Fri, 01 Jan 2027 00:00:00 GMT" },
      body: { error: "the link quota for this period is used up", resetsAt: RESETS_AT },
    });
  });

  it("reads the metadata whatever its case", () => {
    const f = quotaFailure(exhausted({ "quota-http-status": "402", "QUOTA-RESETS-AT": RESETS_AT }));
    expect(f?.status).toBe(402);
    expect(f?.headers["retry-after"]).toBe("Fri, 01 Jan 2027 00:00:00 GMT");
  });

  it("is still 402, with nothing to wait for, when the reset time is missing or not a date", () => {
    const metas: Record<string, string>[] = [
      { "Quota-Http-Status": "402" },
      { "Quota-Http-Status": "402", "Quota-Resets-At": "soon" },
    ];
    for (const meta of metas) {
      const f = quotaFailure(exhausted(meta));
      expect(f?.status).toBe(402);
      expect(f?.headers).toEqual({});
      expect(f?.body.resetsAt).toBeUndefined();
    }
  });

  it("answers 429 for a resource_exhausted the quota did not decide", () => {
    expect(quotaFailure(exhausted({}))?.status).toBe(429);
  });

  it("answers 503 when the counters could not be reached", () => {
    const unavailable = new ConnectError(
      "the link quota could not be checked; try again",
      Code.Unavailable,
      {
        "Quota-Http-Status": "503",
      },
    );
    expect(quotaFailure(unavailable)).toEqual({
      status: 503,
      headers: {},
      body: { error: "the link quota could not be checked; try again" },
    });
  });

  it("leaves everything else to the caller", () => {
    expect(quotaFailure(new ConnectError("long_url is required", Code.InvalidArgument))).toBeUndefined();
    expect(quotaFailure(new ConnectError("taken", Code.AlreadyExists))).toBeUndefined();
    expect(quotaFailure(new SyntaxError("Unexpected token"))).toBeUndefined();
    expect(quotaFailure("refused")).toBeUndefined();
  });
});

// The same, through the route a browser calls: POST /api/urls.
describe("POST /api/urls", () => {
  let server: Server | undefined;
  afterEach(() => server?.close());

  async function post(error: unknown): Promise<Response> {
    const urls = { create: () => Promise.reject(error) } as unknown as ReturnType<typeof urlsClient>;
    const listening = createServer((req, res) => void serve(req, res, "/nonexistent", urls));
    server = listening;
    await new Promise<void>((resolve) => listening.listen(0, "127.0.0.1", resolve));
    const { port } = listening.address() as AddressInfo;
    return fetch(`http://127.0.0.1:${port}/api/urls`, {
      method: "POST",
      body: JSON.stringify({ longUrl: "https://example.com/a" }),
    });
  }

  it("is 402 with a Retry-After when the customer is at its ceiling", async () => {
    const res = await post(exhausted());
    expect(res.status).toBe(402);
    expect(res.headers.get("retry-after")).toBe("Fri, 01 Jan 2027 00:00:00 GMT");
    expect(await res.json()).toEqual({
      error: "the link quota for this period is used up",
      resetsAt: RESETS_AT,
    });
  });

  it("is 503 when the counters could not be reached", async () => {
    const res = await post(
      new ConnectError("the link quota could not be checked; try again", Code.Unavailable),
    );
    expect(res.status).toBe(503);
  });

  it("is still 400 for a refusal that is about the request", async () => {
    const res = await post(new ConnectError("long_url is required", Code.InvalidArgument));
    expect(res.status).toBe(400);
    expect(((await res.json()) as { error: string }).error).toContain("long_url is required");
  });
});
