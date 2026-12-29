/**
 * What this binary reads, and the shape it reads it into.
 *
 * One file, one schema, validated before anything is constructed — the same
 * rule every other component in this example follows, using this
 * repository's own TypeScript loader. The type below is hand-written beside
 * the schema rather than generated from it: two descriptions that a test
 * holds together beat one that a generator makes untouchable.
 */
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { load } from "@truvity/policy";

import type { Csp } from "./csp.ts";

/** Browser telemetry. Everything here is shipped to every visitor: no secrets. */
export interface Faro {
  enabled: boolean;
  collectorUrl?: string;
  apiKey?: string;
  appName?: string;
  environment?: string;
  sampleRate?: number;
}

/** The authenticated transport; see tls.ts and the tls fragment's schema. */
export interface Tls {
  mode?: "off" | "permissive" | "strict";
  certFile?: string;
  keyFile?: string;
  caFile?: string;
  trustDomain?: string;
  peers?: { namespace: string; serviceAccount: string }[];
}

/**
 * The workload token sent, as `Workload-Token`, on calls to an https address
 * of the URL service, and, with `plainHTTP`, to its configured http address
 * too. Absent sends none; see urls.ts.
 */
export interface WorkloadToken {
  tokenFile?: string;
  plainHTTP?: boolean;
}

/**
 * The admin endpoints (the customer's link limit). Off unless `enabled`; see
 * admin.ts for what else a request needs.
 */
export interface Admin {
  enabled?: boolean;
}

/**
 * Same-origin paths of whatever signs people in front of this service: where
 * the page asks who is signed in, and the page that signs out. Absent shows
 * neither; see ../ui/account.ts.
 */
export interface Account {
  whoamiPath: string;
  signOutPath: string;
}

export interface Web {
  account?: Account;
  listen: { address: string };
  probes: { address: string };
  log?: { level: string };
  drain?: { seconds: number };
  tls?: Tls;
  workloadToken?: WorkloadToken;
  urls: { address: string };
  assets: { directory: string };
  csp?: Csp;
  faro?: Faro;
  admin?: Admin;
}

// Carried beside the code, so the binary validates against the schema it
// SHIPPED with rather than one a deployment happens to have mounted beside
// it. The source of truth is ../schemas/web.json and the build copies it —
// see vite.config.ts.
const here = dirname(fileURLToPath(import.meta.url));

export function schema(): object {
  return JSON.parse(readFileSync(join(here, "web.schema.json"), "utf8")) as object;
}

export function read(path: string): Web {
  return load<Web>(path, schema());
}
