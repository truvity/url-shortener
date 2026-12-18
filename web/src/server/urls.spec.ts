import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { context, trace } from "@opentelemetry/api";
import {
  InMemorySpanExporter,
  NodeTracerProvider,
  SimpleSpanProcessor,
} from "@opentelemetry/sdk-trace-node";
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";

import { tracing, WORKLOAD_TOKEN_HEADER, workloadToken } from "./urls.ts";

const exporter = new InMemorySpanExporter();
const provider = new NodeTracerProvider({ spanProcessors: [new SimpleSpanProcessor(exporter)] });

beforeAll(() => provider.register());
afterAll(() => provider.shutdown());
beforeEach(() => exporter.reset());

function call(header: Headers, fail?: Error) {
  const req = {
    service: { typeName: "urlshortener.v1.UrlsService" },
    method: { name: "GetURL" },
    header,
  };
  const next = () => (fail ? Promise.reject(fail) : Promise.resolve({}));
  // biome-ignore lint/suspicious/noExplicitAny: a fake request/next pair for the interceptor, not the real Connect shape.
  return tracing(next as any)(req as any);
}

describe("the outbound call", () => {
  it("puts the trace context on the wire, naming the client span as the parent", async () => {
    const tracer = trace.getTracer("test");
    const server = tracer.startSpan("GET /api/url");
    const header = new Headers();

    await context.with(trace.setSpan(context.active(), server), () => call(header));
    server.end();

    // biome-ignore lint/style/noNonNullAssertion: absent means the test itself failed to produce a client span, which the next assertion already reports.
    const client = exporter.getFinishedSpans().find((s) => s.kind === 2)!;
    expect(client.name).toBe("urlshortener.v1.UrlsService/GetURL");
    expect(client.parentSpanContext?.spanId).toBe(server.spanContext().spanId);
    // The callee reads THIS header to become the client's child; a wrong
    // span id here would attach it to the request instead.
    expect(header.get("traceparent")).toContain(
      `${client.spanContext().traceId}-${client.spanContext().spanId}`,
    );
  });

  it("marks the span failed and lets the error through", async () => {
    await expect(call(new Headers(), new Error("refused"))).rejects.toThrow("refused");

    // biome-ignore lint/style/noNonNullAssertion: absent means the test itself failed to produce a span, which the next assertion already reports.
    const client = exporter.getFinishedSpans()[0]!;
    expect(client.status.code).toBe(2);
    expect(client.events.map((e) => e.name)).toContain("exception");
  });
});

describe("the workload token", () => {
  const dir = mkdtempSync(join(tmpdir(), "workload-token-"));
  const file = join(dir, "token");
  afterAll(() => rmSync(dir, { recursive: true, force: true }));

  // What the interceptor hands the next link of the chain, as the header
  // that link would put on the wire; null while `next` was never reached.
  async function send(url: string, tokenFile: string): Promise<string | null | undefined> {
    const header = new Headers();
    let seen: string | null | undefined;
    const next = (req: { header: Headers }) => {
      seen = req.header.get(WORKLOAD_TOKEN_HEADER);
      return Promise.resolve({});
    };
    // biome-ignore lint/suspicious/noExplicitAny: a fake request/next pair for the interceptor, not the real Connect shape.
    await workloadToken(tokenFile)(next as any)({ url, header } as any);
    return seen;
  }

  it("is sent on a call to an https address", async () => {
    writeFileSync(file, "tok-1\n");
    expect(await send("https://urls:8080/urlshortener.v1.UrlsService/Get", file)).toBe("tok-1");
  });

  it("is never sent over cleartext, and the file is not even read", async () => {
    // A file that does not exist: reading it would fail the call.
    const absent = join(dir, "absent");
    expect(await send("http://urls:8080/urlshortener.v1.UrlsService/Get", absent)).toBeNull();
  });

  it("is read afresh for every call", async () => {
    writeFileSync(file, "first");
    expect(await send("https://urls:8080/x", file)).toBe("first");
    writeFileSync(file, "second");
    expect(await send("https://urls:8080/x", file)).toBe("second");
  });

  it("fails the call, naming the file, when it is missing or empty", async () => {
    await expect(send("https://urls:8080/x", join(dir, "absent"))).rejects.toThrow(
      /read the workload token/,
    );
    writeFileSync(file, " \n");
    await expect(send("https://urls:8080/x", file)).rejects.toThrow(/is empty/);
  });
});
