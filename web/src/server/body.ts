import type { IncomingMessage } from "node:http";

/** The request body is larger than an endpoint of this server accepts. */
export class BodyTooLarge extends Error {
  constructor() {
    super("the request body is larger than this endpoint accepts");
  }
}

// readBody collects a request body with a CEILING on it. Without one a
// single request can make this process hold as much memory as somebody
// cares to send it.
export async function readBody(req: IncomingMessage): Promise<string> {
  const LIMIT = 64 * 1024;
  let size = 0;
  const chunks: Buffer[] = [];
  for await (const chunk of req) {
    size += (chunk as Buffer).length;
    if (size > LIMIT) {
      throw new BodyTooLarge();
    }
    chunks.push(chunk as Buffer);
  }
  return Buffer.concat(chunks).toString("utf8");
}
