/**
 * The client for the service that owns the tables.
 *
 * ONE plugin generated the descriptors this imports, and the client is built
 * from them — there is no hand-written request shape anywhere, which is the
 * point of a schema living in the repository with a build configuration
 * beside it.
 */
import { createClient, type Client, type Interceptor } from "@connectrpc/connect";
import { context, propagation, SpanKind, SpanStatusCode, trace } from "@opentelemetry/api";
import { createGrpcTransport } from "@connectrpc/connect-node";

import type { Tls } from "./config.ts";
import { type Report, tlsOptions } from "./tls.ts";
import { LimitsService } from "../gen/urlshortener/v1/limits_pb.ts";
import { UrlsService } from "../gen/urlshortener/v1/urls_pb.ts";

/**
 * gRPC over HTTP/2.
 *
 * This transport is HTTP/2 only — there is no version to choose — and the
 * URL's SCHEME decides whether it is cleartext or TLS. So `http://` here is
 * cleartext HTTP/2, which is what a gRPC call in the cluster needs when the
 * transport identity is off, and `https://` is the same call once it is on.
 * The address carries that decision because the chart renders the address.
 * With `tls` on, the connection presents the mounted identity and trusts the
 * platform's bundle (tls.ts); Node's own roots would never include it.
 */
export function urlsClient(address: string, tls?: Tls, report?: Report): Client<typeof UrlsService> {
  return createClient(UrlsService, transport(address, tls, report));
}

/**
 * The client for the customer's link limit, on the same service, address and
 * transport as {@link urlsClient}: the same TLS identity, the same trace
 * interceptor. It is a second client rather than a second connection kind
 * because `urls` serves both on one listener.
 *
 * `urls` admits this service to the front end's account alone (its
 * `limits.peers`), read from the certificate this client presents. Nothing
 * here chooses the customer: the service has no field for one.
 */
export function limitsClient(address: string, tls?: Tls, report?: Report): Client<typeof LimitsService> {
  return createClient(LimitsService, transport(address, tls, report));
}

function transport(address: string, tls?: Tls, report?: Report): ReturnType<typeof createGrpcTransport> {
  return createGrpcTransport({
    baseUrl: address,
    interceptors: [tracing],
    nodeOptions: tlsOptions(tls, report),
  });
}

/**
 * One CLIENT span per call, and the trace context on the wire.
 *
 * Without the header the callee starts a trace of its own: the store fills
 * with two half-traces per request, each looking complete, and nothing shows
 * that one caused the other. The span is named for the procedure, never the
 * arguments, because a span name is a dimension.
 */
export const tracing: Interceptor = (next) => async (req) => {
  const tracer = trace.getTracer("url-shortener-web");
  const span = tracer.startSpan(
    `${req.service.typeName}/${req.method.name}`,
    {
      kind: SpanKind.CLIENT,
      attributes: {
        "rpc.system": "grpc",
        "rpc.service": req.service.typeName,
        "rpc.method": req.method.name,
      },
    },
    context.active(),
  );
  propagation.inject(trace.setSpan(context.active(), span), req.header, {
    set: (carrier, key, value) => carrier.set(key, value),
  });
  try {
    return await context.with(trace.setSpan(context.active(), span), () => next(req));
  } catch (error) {
    span.recordException(error as Error);
    span.setStatus({ code: SpanStatusCode.ERROR });
    throw error;
  } finally {
    span.end();
  }
};
