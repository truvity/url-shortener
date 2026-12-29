import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http2";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { context, trace } from "@opentelemetry/api";
import {
  InMemorySpanExporter,
  NodeTracerProvider,
  SimpleSpanProcessor,
} from "@opentelemetry/sdk-trace-node";
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";

import { limitsClient, tracing, urlsClient, WORKLOAD_TOKEN_HEADER, workloadToken } from "./urls.ts";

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
  async function send(url: string, tokenFile: string, plain?: string): Promise<string | null | undefined> {
    const header = new Headers();
    let seen: string | null | undefined;
    const next = (req: { header: Headers }) => {
      seen = req.header.get(WORKLOAD_TOKEN_HEADER);
      return Promise.resolve({});
    };
    // biome-ignore lint/suspicious/noExplicitAny: a fake request/next pair for the interceptor, not the real Connect shape.
    await workloadToken(tokenFile, plain)(next as any)({ url, header } as any);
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

  it("goes over http to the one address that was named, and to no other", async () => {
    writeFileSync(file, "tok-1");
    const plain = "http://urls-peer:8444";
    expect(await send("http://urls-peer:8444/urlshortener.v1.UrlsService/Get", file, plain)).toBe("tok-1");
    // Another port, another host, a name that only starts the same: none of
    // them is that listener, and the file is not even read for them.
    const absent = join(dir, "absent");
    for (const url of [
      "http://urls-peer:8080/x",
      "http://urls:8444/x",
      "http://urls-peer.example.com:8444/x",
      "http://urls-peer:8444@example.com/x",
    ]) {
      expect(await send(url, absent, plain)).toBeNull();
    }
  });

  it("reaches the listener from a client told `plainHTTP`, and only from one", async () => {
    writeFileSync(file, "tok-1");
    const seen: (string | string[] | undefined)[] = [];
    const server = createServer();
    server.on("stream", (stream, headers) => {
      seen.push(headers[WORKLOAD_TOKEN_HEADER.toLowerCase()]);
      stream.respond({ ":status": 401 });
      stream.end();
    });
    await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
    const address = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    try {
      for (const plainHTTP of [true, false]) {
        const token = { tokenFile: file, plainHTTP };
        await expect(urlsClient(address, undefined, undefined, token).get({})).rejects.toThrow();
        await expect(limitsClient(address, undefined, undefined, token).getUsage({})).rejects.toThrow();
      }
      expect(seen).toEqual(["tok-1", "tok-1", undefined, undefined]);
    } finally {
      server.close();
    }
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
