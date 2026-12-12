import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { mkdtempSync, writeFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";

import { ADMIN_ROUTE, authorizeAdmin, ROUTE_HEADER, type AdminOptions } from "./admin.ts";
import { serve } from "./main.ts";
import type { urlsClient } from "./urls.ts";
import {
  GetLimitResponseSchema,
  GetUsageResponseSchema,
  LimitSchema,
  LimitSource,
  SetLimitResponseSchema,
} from "../gen/urlshortener/v1/limits_pb.ts";

const MARK = { [ROUTE_HEADER]: ADMIN_ROUTE };
const JSON_BODY = { "content-type": "application/json" };
const METER = "url-shortener.links.created";

type Line = { level: string; message: string; rest?: Record<string, unknown> };

// A fake LimitsService client: what each method answers, and what it was asked.
function fakeLimits(
  over: Partial<Record<"getLimit" | "setLimit" | "deleteLimit" | "getUsage", unknown>> = {},
) {
  const calls: { method: string; request: unknown }[] = [];
  const record = (method: string, answer: () => unknown) => (request: unknown) => {
    calls.push({ method, request });
    return Promise.resolve().then(answer);
  };
  const answer = (method: string, fallback: () => unknown): (() => unknown) =>
    over[method as keyof typeof over] === undefined
      ? fallback
      : () => {
          const v = over[method as keyof typeof over];
          if (v instanceof Error) throw v;
          return v;
        };
  const limits = {
    getUsage: record(
      "getUsage",
      answer("getUsage", () =>
        create(GetUsageResponseSchema, {
          meter: METER,
          period: "2026-12",
          used: 7n,
          ceiling: 100n,
          source: LimitSource.DEFAULT,
          mode: "on",
          resetsAt: timestampFromMs(Date.UTC(2027, 0, 1)),
          approximate: true,
        }),
      ),
    ),
    getLimit: record(
      "getLimit",
      answer("getLimit", () => create(GetLimitResponseSchema, {})),
    ),
    setLimit: record(
      "setLimit",
      answer("setLimit", () =>
        create(SetLimitResponseSchema, {
          limit: create(LimitSchema, {
            ceiling: 500n,
            updatedAt: timestampFromMs(Date.UTC(2026, 11, 12, 10, 0, 0)),
          }),
        }),
      ),
    ),
    deleteLimit: record(
      "deleteLimit",
      answer("deleteLimit", () => ({})),
    ),
  } as unknown as AdminOptions["limits"];
  return { limits, calls };
}

describe("authorizeAdmin", () => {
  const req = (headers: Record<string, string | string[] | undefined>) => ({ headers });

  it("refuses with the switch off, whatever the request carries", () => {
    expect(authorizeAdmin(req(MARK), false)).toBe("switch-off");
    expect(authorizeAdmin(req({}), false)).toBe("switch-off");
  });

  it("refuses with the switch on and no route marker", () => {
    expect(authorizeAdmin(req({}), true)).toBe("no-route-marker");
  });

  it("refuses a marker that is not exactly the admin one", () => {
    for (const value of ["", "Admin", "admin, admin", "admin,other", "other", " admin"]) {
      expect(authorizeAdmin(req({ [ROUTE_HEADER]: value }), true), value).toBe("no-route-marker");
    }
    expect(authorizeAdmin(req({ [ROUTE_HEADER]: ["admin", "admin"] }), true)).toBe("no-route-marker");
  });

  it("allows when the switch is on and the request carries the marker", () => {
    expect(authorizeAdmin(req(MARK), true)).toBeUndefined();
  });

  it("is not satisfied by a switch that is merely truthy", () => {
    expect(authorizeAdmin(req(MARK), "yes" as unknown as boolean)).toBe("switch-off");
  });
});

describe("/api/admin/quota", () => {
  let server: Server | undefined;
  afterEach(() => server?.close());

  async function start(
    options: { enabled?: boolean; omitOptions?: boolean; limits?: AdminOptions["limits"] } = {},
  ) {
    const lines: Line[] = [];
    const fake = fakeLimits();
    const limits = options.limits ?? fake.limits;
    const admin: AdminOptions | undefined = options.omitOptions
      ? undefined
      : {
          enabled: options.enabled ?? true,
          limits,
          log: (level, message, rest) => lines.push({ level, message, rest }),
        };
    const assets = mkdtempSync(join(tmpdir(), "assets-"));
    writeFileSync(join(assets, "index.html"), "<!doctype html><title>page</title>");
    const urls = {} as unknown as ReturnType<typeof urlsClient>;
    const listening = createServer((req, res) => void serve(req, res, assets, urls, undefined, admin));
    server = listening;
    await new Promise<void>((resolve) => listening.listen(0, "127.0.0.1", resolve));
    const { port } = listening.address() as AddressInfo;
    const call = (path: string, init: RequestInit & { headers?: Record<string, string> } = {}) =>
      fetch(`http://127.0.0.1:${port}${path}`, { ...init, headers: { ...MARK, ...init.headers } });
    return { call, lines, calls: fake.calls, port };
  }

  describe("the guard", () => {
    it("refuses every route with the switch off, saying nothing of why", async () => {
      const t = await start({ enabled: false });
      for (const [method, path] of [
        ["GET", "/api/admin/quota"],
        ["PUT", "/api/admin/quota"],
        ["DELETE", `/api/admin/quota?meter=${METER}`],
        ["GET", "/api/admin/anything-else"],
      ] as const) {
        const res = await t.call(path, {
          method,
          headers: JSON_BODY,
          body: method === "PUT" ? "{}" : undefined,
        });
        expect(res.status, `${method} ${path}`).toBe(403);
        expect(await res.json()).toEqual({ error: "forbidden" });
      }
      expect(t.calls).toEqual([]);
    });

    it("refuses when no admin options were built at all (the switch was never set)", async () => {
      const t = await start({ omitOptions: true });
      const res = await t.call("/api/admin/quota");
      expect(res.status).toBe(403);
      expect(await res.json()).toEqual({ error: "forbidden" });
    });

    it("refuses with the switch on but no route marker", async () => {
      const t = await start();
      const res = await fetch(`http://127.0.0.1:${t.port}/api/admin/quota`);
      expect(res.status).toBe(403);
      expect(await res.json()).toEqual({ error: "forbidden" });
      expect(t.calls).toEqual([]);
      // The log says which half failed; the caller is not told.
      expect(t.lines).toEqual([
        {
          level: "warn",
          message: "an admin request was refused",
          rest: expect.objectContaining({ reason: "no-route-marker" }),
        },
      ]);
    });

    it("refuses a marker with another value", async () => {
      const t = await start();
      const res = await t.call("/api/admin/quota", { headers: { [ROUTE_HEADER]: "app" } });
      expect(res.status).toBe(403);
    });

    it("allows when the switch is on and the marker is present", async () => {
      const t = await start();
      const res = await t.call("/api/admin/quota");
      expect(res.status).toBe(200);
    });

    it("answers 404 for a path under /api/admin/ that is no route, once admitted", async () => {
      const t = await start();
      expect((await t.call("/api/admin/other")).status).toBe(404);
    });

    it("answers 405 for a method the route does not have", async () => {
      const t = await start();
      const res = await t.call("/api/admin/quota", { method: "POST" });
      expect(res.status).toBe(405);
      expect(res.headers.get("allow")).toBe("GET, PUT, DELETE");
    });
  });

  describe("GET", () => {
    it("presents the usage and the stored limit as numbers and ISO strings", async () => {
      const fake = fakeLimits({
        getLimit: create(GetLimitResponseSchema, {
          limit: create(LimitSchema, {
            ceiling: BigInt(Number.MAX_SAFE_INTEGER),
            validFrom: timestampFromMs(Date.UTC(2027, 0, 1)),
            updatedAt: timestampFromMs(Date.UTC(2026, 11, 12, 9, 30, 0, 250)),
          }),
        }),
        getUsage: create(GetUsageResponseSchema, {
          meter: METER,
          period: "2026-12",
          used: 7n,
          ceiling: BigInt(Number.MAX_SAFE_INTEGER),
          source: LimitSource.STORED,
          mode: "on",
          resetsAt: timestampFromMs(Date.UTC(2027, 0, 1)),
          approximate: true,
        }),
      });
      const t = await start({ limits: fake.limits });
      const res = await t.call("/api/admin/quota");
      expect(res.status).toBe(200);
      expect(res.headers.get("cache-control")).toBe("no-store");
      expect(await res.json()).toEqual({
        meter: METER,
        period: "2026-12",
        used: 7,
        ceiling: Number.MAX_SAFE_INTEGER,
        source: "stored",
        mode: "on",
        resetsAt: "2027-01-01T00:00:00.000Z",
        approximate: true,
        limit: {
          ceiling: Number.MAX_SAFE_INTEGER,
          validFrom: "2027-01-01T00:00:00.000Z",
          updatedAt: "2026-12-12T09:30:00.250Z",
        },
      });
      expect(fake.calls.map((c) => c.method).sort()).toEqual(["getLimit", "getUsage"]);
    });

    it("says there is no stored limit as null, for the default meter when none is named", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      const body = (await (await t.call("/api/admin/quota")).json()) as Record<string, unknown>;
      expect(body.limit).toBeNull();
      expect(body.source).toBe("default");
      expect(fake.calls.every((c) => (c.request as { meter: string }).meter === METER)).toBe(true);
    });

    it("refuses a meter name that is not one", async () => {
      const t = await start();
      expect((await t.call("/api/admin/quota?meter=a/b")).status).toBe(400);
      expect((await t.call(`/api/admin/quota?meter=${"x".repeat(129)}`)).status).toBe(400);
    });
  });

  describe("PUT", () => {
    it("sets the ceiling, passes it as an int64 and logs one line", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      const res = await t.call("/api/admin/quota", {
        method: "PUT",
        headers: JSON_BODY,
        body: JSON.stringify({ meter: METER, ceiling: 500, validFrom: "2027-01-01T00:00:00Z" }),
      });
      expect(res.status).toBe(200);
      expect(await res.json()).toEqual({
        limit: { ceiling: 500, validFrom: null, updatedAt: "2026-12-12T10:00:00.000Z" },
      });
      const [call] = fake.calls;
      expect(call?.method).toBe("setLimit");
      expect(call?.request).toMatchObject({ meter: METER, ceiling: 500n });
      expect((call?.request as { validFrom?: { seconds: bigint } } | undefined)?.validFrom?.seconds).toBe(
        BigInt(Date.UTC(2027, 0, 1) / 1000),
      );
      expect(t.lines).toEqual([
        {
          level: "info",
          message: "limit change",
          rest: { method: "SetLimit", meter: METER, outcome: "ok" },
        },
      ]);
    });

    it("accepts a real leap day, in a zone, and keeps the instant", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      for (const [validFrom, ms] of [
        ["2028-02-29T00:00:00Z", Date.UTC(2028, 1, 29)],
        ["2028-02-29T23:59:59.5+02:00", Date.UTC(2028, 1, 29, 21, 59, 59, 500)],
      ] as const) {
        const res = await t.call("/api/admin/quota", {
          method: "PUT",
          headers: JSON_BODY,
          body: JSON.stringify({ meter: METER, ceiling: 1, validFrom }),
        });
        expect(res.status, validFrom).toBe(200);
        const request = fake.calls.at(-1)?.request as { validFrom?: { seconds: bigint; nanos: number } };
        expect(Number(request.validFrom?.seconds) * 1000 + (request.validFrom?.nanos ?? 0) / 1e6).toBe(ms);
      }
    });

    it("accepts 0, which blocks, and the largest ceiling there is, without a validFrom", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      for (const ceiling of [0, Number.MAX_SAFE_INTEGER]) {
        const res = await t.call("/api/admin/quota", {
          method: "PUT",
          headers: JSON_BODY,
          body: JSON.stringify({ meter: METER, ceiling }),
        });
        expect(res.status, String(ceiling)).toBe(200);
      }
      expect(fake.calls.map((c) => (c.request as { ceiling: bigint }).ceiling)).toEqual([
        0n,
        BigInt(Number.MAX_SAFE_INTEGER),
      ]);
      expect(fake.calls.every((c) => (c.request as { validFrom?: unknown }).validFrom === undefined)).toBe(
        true,
      );
    });

    const put = (
      t: { call: (p: string, i: RequestInit & { headers?: Record<string, string> }) => Promise<Response> },
      body: string,
      headers = JSON_BODY,
    ) => t.call("/api/admin/quota", { method: "PUT", headers, body });

    it("refuses what is not a valid change, and never asks the service", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      const bodies: Record<string, string> = {
        "not JSON": "{",
        "an array": "[]",
        null: "null",
        "no meter": JSON.stringify({ ceiling: 1 }),
        "a meter that is not a name": JSON.stringify({ meter: "a b", ceiling: 1 }),
        "a meter that is a number": JSON.stringify({ meter: 5, ceiling: 1 }),
        "no ceiling": JSON.stringify({ meter: METER }),
        "a ceiling as a string": JSON.stringify({ meter: METER, ceiling: "5" }),
        "a negative ceiling": JSON.stringify({ meter: METER, ceiling: -1 }),
        "a fractional ceiling": JSON.stringify({ meter: METER, ceiling: 1.5 }),
        "a ceiling past 2^53-1": `{"meter":"${METER}","ceiling":${BigInt(Number.MAX_SAFE_INTEGER) + 2n}}`,
        "a ceiling of 1e300": `{"meter":"${METER}","ceiling":1e300}`,
        "a field it does not know": JSON.stringify({ meter: METER, ceiling: 1, customer: "other" }),
        "a validFrom that is not a string": JSON.stringify({ meter: METER, ceiling: 1, validFrom: 5 }),
        "a validFrom on February 31": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-02-31T00:00:00Z",
        }),
        "a validFrom on April 31": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-04-31T12:00:00+02:00",
        }),
        "a validFrom on February 29 of a year that is not a leap year": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-02-29T00:00:00Z",
        }),
        "a validFrom at 24:00": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-01-01T24:00:00Z",
        }),
        "a validFrom at minute 60": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-01-01T00:60:00Z",
        }),
        "a validFrom without a zone": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-01-01T00:00:00",
        }),
        "a validFrom that is no date": JSON.stringify({
          meter: METER,
          ceiling: 1,
          validFrom: "2027-13-45T00:00:00Z",
        }),
      };
      for (const [name, body] of Object.entries(bodies)) {
        const res = await put(t, body);
        expect(res.status, name).toBe(400);
        expect(((await res.json()) as { error: string }).error, name).toBeTruthy();
      }
      expect(fake.calls).toEqual([]);
      // One line for each, and each says it was refused.
      expect(t.lines.length).toBe(Object.keys(bodies).length);
      expect(t.lines.every((l) => l.rest?.outcome === "invalid" && l.rest?.method === "SetLimit")).toBe(
        true,
      );
    });

    it("refuses a body that is not application/json", async () => {
      const t = await start();
      const res = await put(t, JSON.stringify({ meter: METER, ceiling: 1 }), {
        "content-type": "text/plain",
      });
      expect(res.status).toBe(415);
      expect(t.calls).toEqual([]);
    });

    it("refuses a body past the size cap", async () => {
      const t = await start();
      const res = await put(
        t,
        JSON.stringify({ meter: METER, ceiling: 1, validFrom: "x".repeat(70 * 1024) }),
      );
      expect(res.status).toBe(413);
      expect(t.calls).toEqual([]);
    });
  });

  describe("DELETE", () => {
    it("removes the limit, answers 204 and logs one line", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      const res = await t.call(`/api/admin/quota?meter=${METER}`, { method: "DELETE" });
      expect(res.status).toBe(204);
      expect(fake.calls).toEqual([{ method: "deleteLimit", request: { meter: METER } }]);
      expect(t.lines).toEqual([
        {
          level: "info",
          message: "limit change",
          rest: { method: "DeleteLimit", meter: METER, outcome: "ok" },
        },
      ]);
    });

    it("needs a meter, and one that is a name", async () => {
      const fake = fakeLimits();
      const t = await start({ limits: fake.limits });
      expect((await t.call("/api/admin/quota", { method: "DELETE" })).status).toBe(400);
      expect((await t.call("/api/admin/quota?meter=a%20b", { method: "DELETE" })).status).toBe(400);
      expect(fake.calls).toEqual([]);
    });
  });

  describe("what the limits service answers", () => {
    const change = { meter: METER, ceiling: 5 };
    // Each route, with the service failing the way the case says.
    async function every(error: Error) {
      const methods = ["getUsage", "getLimit", "setLimit", "deleteLimit"] as const;
      const fake = fakeLimits(Object.fromEntries(methods.map((m) => [m, error])));
      const t = await start({ limits: fake.limits });
      return {
        t,
        get: await t.call("/api/admin/quota"),
        put: await t.call("/api/admin/quota", {
          method: "PUT",
          headers: JSON_BODY,
          body: JSON.stringify(change),
        }),
        del: await t.call(`/api/admin/quota?meter=${METER}`, { method: "DELETE" }),
      };
    }

    it("is 400 with the service's words when the request is invalid", async () => {
      const r = await every(new ConnectError("ceiling must be from 0 to 2^53-1", Code.InvalidArgument));
      for (const res of [r.get, r.put, r.del]) {
        expect(res.status).toBe(400);
        expect(await res.json()).toEqual({ error: "ceiling must be from 0 to 2^53-1" });
      }
    });

    it('is 404 "limits are not enabled" when quota is off', async () => {
      const r = await every(new ConnectError("quota is off", Code.FailedPrecondition));
      for (const res of [r.get, r.put, r.del]) {
        expect(res.status).toBe(404);
        expect(await res.json()).toEqual({ error: "limits are not enabled" });
      }
    });

    it("is 503 when the service is unavailable, and tells no more than that", async () => {
      const r = await every(
        new ConnectError("dial tcp 10.1.2.3:8080: connection refused", Code.Unavailable),
      );
      for (const res of [r.get, r.put, r.del]) {
        expect(res.status).toBe(503);
        const text = await res.text();
        expect(JSON.parse(text)).toEqual({ error: "the limits service is unavailable" });
        expect(text).not.toContain("10.1.2.3");
      }
    });

    it("is 502 for anything else, with no raw detail", async () => {
      const codes = [
        Code.Internal,
        Code.PermissionDenied,
        Code.Unknown,
        Code.DeadlineExceeded,
        Code.Unimplemented,
      ];
      for (const code of codes) {
        const r = await every(new ConnectError("pq: password authentication failed for user urls_rw", code));
        for (const res of [r.get, r.put, r.del]) {
          expect(res.status, Code[code]).toBe(502);
          const text = await res.text();
          expect(JSON.parse(text)).toEqual({ error: "the limits service could not answer" });
          expect(text).not.toContain("password");
        }
        server?.close();
      }
    });

    it("is 502 for an error that is not a Connect error at all", async () => {
      const r = await every(new Error("socket hang up"));
      expect(r.get.status).toBe(502);
      expect(await r.get.text()).not.toContain("socket");
    });

    it("keeps the detail in the log and logs the outcome of each change", async () => {
      const r = await every(new ConnectError("pq: password authentication failed", Code.Internal));
      const lines = r.t.lines.filter((l) => l.message === "limit change");
      expect(lines.map((l) => l.rest)).toEqual([
        { method: "SetLimit", meter: METER, outcome: "failed" },
        { method: "DeleteLimit", meter: METER, outcome: "failed" },
      ]);
      const detail = r.t.lines.find((l) => l.level === "error" && l.rest?.method === "SetLimit");
      expect(detail?.rest?.detail).toContain("password");
    });

    it("logs a refused change by what refused it", async () => {
      const off = await every(new ConnectError("quota is off", Code.FailedPrecondition));
      expect(off.t.lines.map((l) => l.rest?.outcome)).toEqual(["not enabled", "not enabled"]);
      const bad = await every(new ConnectError("bad", Code.InvalidArgument));
      expect(bad.t.lines.map((l) => l.rest?.outcome)).toEqual(["invalid", "invalid"]);
    });
  });

  describe("the page", () => {
    it("serves index.html at /admin/quota to a request the guard admits", async () => {
      const t = await start();
      const res = await t.call("/admin/quota");
      expect(res.status).toBe(200);
      expect(await res.text()).toContain("<title>page</title>");
    });

    it("does not serve it with the switch off, or without the marker: the path does not exist", async () => {
      const off = await start({ enabled: false });
      expect((await off.call("/admin/quota")).status).toBe(404);
      server?.close();
      const none = await start({ omitOptions: true });
      expect((await none.call("/admin/quota")).status).toBe(404);
      server?.close();
      const noMarker = await start();
      expect((await fetch(`http://127.0.0.1:${noMarker.port}/admin/quota`)).status).toBe(404);
    });

    it("serves no other deep link", async () => {
      const t = await start();
      expect((await t.call("/admin/other")).status).toBe(404);
    });
  });
});
