/**
 * The admin endpoints: the customer's link limit, as JSON, under
 * `/api/admin/quota`. The browser never reaches `urls`; this server asks it.
 *
 *   GET    /api/admin/quota[?meter=...]  the usage and the stored limit
 *   PUT    /api/admin/quota              body {meter, ceiling, validFrom?}
 *   DELETE /api/admin/quota?meter=...    back to the plan's default
 *
 * ## Who may call: deny by default
 *
 * This server has no sign-in and no notion of an administrator. App.tsx says
 * why: who may reach a page is the PLATFORM's decision, made at the route in
 * front of it. Every other route here is as open as that route is. These are
 * not: they change how many links a customer may create, so they are refused
 * unless TWO things hold, and {@link authorizeAdmin} is the only place that
 * decides:
 *
 *  1. the configuration switch `admin.enabled` is on. It is off by default,
 *     and an install that never set it serves none of this, whatever any
 *     request carries;
 *  2. the request carries the ROUTE MARKER: the header
 *     {@link ROUTE_HEADER} with the value {@link ADMIN_ROUTE}.
 *
 * The marker is only worth anything because of what stands in front of this
 * server, and it is two things. (a) The gateway SETS it on the route rule that
 * matches `/admin` and `/api/admin` (the rule the platform attaches its
 * stricter sign-in to) and REMOVES it, whatever the client sent, on every other
 * rule of the route; the chart renders both. (b) The web pods admit only the
 * gateway on the network (the chart's `networkPolicy.web`): a pod that could
 * call this server directly would write the header itself and skip the gateway
 * and its policy. The chart refuses to switch `admin.enabled` on without the
 * route and that policy. A request that carries the marker has then been
 * through the admin rule and its policy. Any other HTTPRoute to this server,
 * created outside the chart, is the platform's to forbid. The switch is how an
 * install says "all of that is there": with it off the header is ignored.
 *
 * A refusal is a bare 403 that says nothing of which of the two failed; the
 * log says.
 *
 * ## What it does not do
 *
 * It does not know who is calling, so it cannot say who changed a limit: a
 * change is a log line (method, meter, outcome) and `urls` logs the values.
 * It does not choose the customer: there is no field for one, here or in the
 * service, which acts for the installation's configured customer only.
 */
import { Code, ConnectError, type Client } from "@connectrpc/connect";
import { timestampFromMs, type Timestamp } from "@bufbuild/protobuf/wkt";
import type { IncomingMessage, ServerResponse } from "node:http";

import { BodyTooLarge, readBody } from "./body.ts";
import { LimitSource, type LimitsService } from "../gen/urlshortener/v1/limits_pb.ts";

/** The route marker's header. Documented in the chart's values (`web.admin`). */
export const ROUTE_HEADER = "x-urlshortener-route";
/** The one value of {@link ROUTE_HEADER} that marks the admin route rule. */
export const ADMIN_ROUTE = "admin";
/** The page that will show the limit (a later change); the same guard covers it. */
export const ADMIN_PAGE = "/admin/quota";

const QUOTA = "/api/admin/quota";
/** The one meter there is today. A caller may name another; `urls` validates it. */
const DEFAULT_METER = "url-shortener.links.created";
const METER = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
/** What a JSON number carries exactly, and what `urls` accepts as a ceiling. */
const MAX_CEILING = Number.MAX_SAFE_INTEGER;
const ISO = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.\d{1,9})?)?(?:Z|[+-]\d{2}:\d{2})$/;

export type Log = (level: string, message: string, rest?: Record<string, unknown>) => void;

export interface AdminOptions {
  /** `admin.enabled` of the configuration. */
  enabled: boolean;
  limits: Pick<Client<typeof LimitsService>, "getLimit" | "setLimit" | "deleteLimit" | "getUsage">;
  log: Log;
}

/** Why a request was refused. Only the log sees it. */
export type Refusal = "switch-off" | "no-route-marker";

/**
 * The one decision: undefined when the request may use the admin endpoints,
 * else why not. See the file's comment for what each half rests on.
 *
 * The header must be exactly {@link ADMIN_ROUTE}: Node joins repeated headers
 * with a comma, so a request carrying the marker twice, or the marker and
 * something else, is not the marker.
 */
export function authorizeAdmin(
  req: Pick<IncomingMessage, "headers">,
  enabled: boolean,
): Refusal | undefined {
  if (enabled !== true) return "switch-off";
  if (req.headers[ROUTE_HEADER] !== ADMIN_ROUTE) return "no-route-marker";
  return undefined;
}

function reply(res: ServerResponse, status: number, body?: unknown): void {
  const headers = { "content-type": "application/json", "cache-control": "no-store" };
  if (body === undefined) {
    res.writeHead(status, { "cache-control": "no-store" }).end();
    return;
  }
  res.writeHead(status, headers);
  res.end(JSON.stringify(body));
}

/**
 * Serves a request for `/api/admin/*`. EVERY such request is decided by
 * {@link authorizeAdmin} first, a path that is not a route included, so the
 * answer for a refused caller does not depend on what exists. `admin` is
 * undefined when the switch is off.
 */
export async function handleAdmin(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
  admin: AdminOptions | undefined,
  log: Log,
): Promise<void> {
  const refused = authorizeAdmin(req, admin?.enabled === true);
  if (refused !== undefined || admin === undefined) {
    // The reason is for the log; the caller is told only that it is refused.
    log("warn", "an admin request was refused", {
      method: req.method,
      route: url.pathname === QUOTA ? QUOTA : "/api/admin/*",
      reason: refused ?? "switch-off",
    });
    reply(res, 403, { error: "forbidden" });
    return;
  }
  if (url.pathname !== QUOTA) {
    reply(res, 404, { error: "not found" });
    return;
  }
  switch (req.method) {
    case "GET":
      return get(res, url, admin);
    case "PUT":
      return put(req, res, admin);
    case "DELETE":
      return del(res, url, admin);
    default:
      res.setHeader("allow", "GET, PUT, DELETE");
      reply(res, 405, { error: "method not allowed" });
  }
}

async function get(res: ServerResponse, url: URL, admin: AdminOptions): Promise<void> {
  const meter = meterOf(url.searchParams.get("meter") ?? DEFAULT_METER);
  if (meter === undefined) {
    reply(res, 400, { error: "meter is not a meter name" });
    return;
  }
  try {
    const [usage, stored] = await Promise.all([
      admin.limits.getUsage({ meter }),
      admin.limits.getLimit({ meter }),
    ]);
    reply(res, 200, {
      meter: usage.meter,
      period: usage.period,
      // APPROXIMATE, always: a counter serves admission, not billing. The
      // page says so beside the number; `approximate` is the contract.
      used: Number(usage.used),
      ceiling: Number(usage.ceiling),
      source: sourceName(usage.source),
      mode: usage.mode,
      resetsAt: iso(usage.resetsAt),
      approximate: usage.approximate,
      limit: stored.limit === undefined ? null : presentLimit(stored.limit),
    });
  } catch (error) {
    failure(res, error, admin.log, "GetLimit");
  }
}

async function put(req: IncomingMessage, res: ServerResponse, admin: AdminOptions): Promise<void> {
  const change = await readChange(req, res);
  if (change === undefined) {
    // Said once, in one line, like every other change: a refusal is an outcome.
    admin.log("warn", "limit change", { method: "SetLimit", outcome: "invalid" });
    return;
  }
  try {
    const answer = await admin.limits.setLimit({
      meter: change.meter,
      ceiling: BigInt(change.ceiling),
      validFrom: change.validFromMs === undefined ? undefined : timestampFromMs(change.validFromMs),
    });
    admin.log("info", "limit change", { method: "SetLimit", meter: change.meter, outcome: "ok" });
    reply(res, 200, { limit: answer.limit === undefined ? null : presentLimit(answer.limit) });
  } catch (error) {
    failure(res, error, admin.log, "SetLimit", change.meter);
  }
}

async function del(res: ServerResponse, url: URL, admin: AdminOptions): Promise<void> {
  const asked = url.searchParams.get("meter");
  const meter = asked === null ? undefined : meterOf(asked);
  if (meter === undefined) {
    admin.log("warn", "limit change", { method: "DeleteLimit", outcome: "invalid" });
    reply(res, 400, { error: "meter is required, and must be a meter name" });
    return;
  }
  try {
    await admin.limits.deleteLimit({ meter });
    admin.log("info", "limit change", { method: "DeleteLimit", meter, outcome: "ok" });
    reply(res, 204);
  } catch (error) {
    failure(res, error, admin.log, "DeleteLimit", meter);
  }
}

interface Change {
  meter: string;
  ceiling: number;
  validFromMs?: number;
}

/** Reads and validates a PUT body; answers the refusal itself and returns undefined. */
async function readChange(req: IncomingMessage, res: ServerResponse): Promise<Change | undefined> {
  const bad = (status: number, error: string): undefined => {
    reply(res, status, { error });
    return undefined;
  };
  if (!(req.headers["content-type"] ?? "").toLowerCase().startsWith("application/json")) {
    return bad(415, "the body must be application/json");
  }
  let text: string;
  try {
    text = await readBody(req);
  } catch (error) {
    return error instanceof BodyTooLarge ? bad(413, error.message) : bad(400, "the body could not be read");
  }
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    return bad(400, "the body is not valid JSON");
  }
  if (typeof body !== "object" || body === null || Array.isArray(body)) {
    return bad(400, "the body must be a JSON object");
  }
  const fields = body as Record<string, unknown>;
  for (const key of Object.keys(fields)) {
    if (key !== "meter" && key !== "ceiling" && key !== "validFrom") {
      return bad(400, "the body has a field this endpoint does not know");
    }
  }
  const meter = typeof fields.meter === "string" ? meterOf(fields.meter) : undefined;
  if (meter === undefined) {
    return bad(400, "meter is required, and must be a meter name");
  }
  const ceiling = fields.ceiling;
  if (
    typeof ceiling !== "number" ||
    !Number.isSafeInteger(ceiling) ||
    ceiling < 0 ||
    ceiling > MAX_CEILING
  ) {
    return bad(400, "ceiling must be an integer from 0 to 2^53-1");
  }
  const change: Change = { meter, ceiling };
  if (fields.validFrom !== undefined && fields.validFrom !== null) {
    const at = typeof fields.validFrom === "string" ? exactTime(fields.validFrom) : Number.NaN;
    if (Number.isNaN(at)) {
      return bad(
        400,
        "validFrom must be an ISO 8601 timestamp with a zone, for example 2027-01-01T00:00:00Z",
      );
    }
    change.validFromMs = at;
  }
  return change;
}

/**
 * The instant of an ISO 8601 timestamp with a zone, in milliseconds, or NaN
 * when it is not one. `Date.parse` alone is too kind: it reads 2027-02-31 as
 * 2027-03-03 and T24:00:00Z as the next day's midnight, and a limit that takes
 * effect on a day nobody wrote is worse than a refusal. So the calendar and
 * clock fields as written must survive a round trip through a Date: the
 * fields are read back as UTC (the zone only shifts the instant, never which
 * fields are valid) and must equal what was typed.
 */
function exactTime(text: string): number {
  const m = ISO.exec(text);
  if (m === null) return Number.NaN;
  const [year, month, day, hour, minute, second] = [m[1], m[2], m[3], m[4], m[5], m[6] ?? "0"].map(
    Number,
  ) as [number, number, number, number, number, number];
  // setUTCFullYear, because Date.UTC reads the years 0 to 99 as 1900 to 1999.
  const wall = new Date(0);
  wall.setUTCFullYear(year, month - 1, day);
  wall.setUTCHours(hour, minute, second, 0);
  if (
    wall.getUTCFullYear() !== year ||
    wall.getUTCMonth() !== month - 1 ||
    wall.getUTCDate() !== day ||
    wall.getUTCHours() !== hour ||
    wall.getUTCMinutes() !== minute ||
    wall.getUTCSeconds() !== second
  ) {
    return Number.NaN;
  }
  return Date.parse(text);
}

function meterOf(value: string): string | undefined {
  return METER.test(value) ? value : undefined;
}

/**
 * What `urls` said, as HTTP. The caller sees its own mistake (400) and that the
 * feature is off (404); anything that is this side's or the service's failure
 * is 503 or 502 and says only that, never the service's words: those can name
 * an address, a peer or a database. The log has them.
 */
function failure(res: ServerResponse, error: unknown, log: Log, method: string, meter?: string): void {
  const e = ConnectError.from(error);
  const mutation = method === "SetLimit" || method === "DeleteLimit";
  switch (e.code) {
    case Code.InvalidArgument:
      if (mutation) log("warn", "limit change", { method, meter, outcome: "invalid" });
      reply(res, 400, { error: e.rawMessage });
      return;
    case Code.FailedPrecondition:
      // `urls` answers this for exactly one thing: quota is off.
      if (mutation) log("warn", "limit change", { method, meter, outcome: "not enabled" });
      reply(res, 404, { error: "limits are not enabled" });
      return;
    case Code.Unavailable:
      log("error", "the limits service is unavailable", detail(method, e));
      if (mutation) log("warn", "limit change", { method, meter, outcome: "failed" });
      reply(res, 503, { error: "the limits service is unavailable" });
      return;
    default:
      log("error", "the limits service could not answer", detail(method, e));
      if (mutation) log("warn", "limit change", { method, meter, outcome: "failed" });
      reply(res, 502, { error: "the limits service could not answer" });
  }
}

function detail(method: string, e: ConnectError): Record<string, unknown> {
  const cause = e.cause as { message?: string; code?: string } | undefined;
  return {
    method,
    code: Code[e.code],
    detail: e.rawMessage,
    ...(cause ? { cause: cause.message ?? String(cause), causeCode: cause.code } : {}),
  };
}

function sourceName(source: LimitSource): "default" | "stored" | "unknown" {
  if (source === LimitSource.DEFAULT) return "default";
  if (source === LimitSource.STORED) return "stored";
  return "unknown";
}

// Timestamps are ISO strings and 64-bit counts are numbers, as `present()` in
// main.ts does for a link: JSON has no Timestamp, and a BigInt is refused by
// JSON.stringify at the boundary rather than where it was decided.
function iso(t: Timestamp | undefined): string | null {
  return t === undefined
    ? null
    : new Date(Number(t.seconds) * 1000 + Math.floor(t.nanos / 1e6)).toISOString();
}

function presentLimit(limit: { ceiling: bigint; validFrom?: Timestamp; updatedAt?: Timestamp }): {
  ceiling: number;
  validFrom: string | null;
  updatedAt: string | null;
} {
  return {
    ceiling: Number(limit.ceiling),
    validFrom: iso(limit.validFrom),
    updatedAt: iso(limit.updatedAt),
  };
}
