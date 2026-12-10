/**
 * What the front end tells a browser when creating a link is refused for
 * quota, or because the quota could not be checked.
 *
 * The URL service answers over Connect, which has no 402 and no way to say
 * "payment required" in a status. It uses the code `resource_exhausted` for a
 * customer at its ceiling and says what the quota decided in the error's
 * metadata:
 *
 *   Quota-Http-Status  the HTTP status a product answers: `402`
 *   Quota-Resets-At    when the counter starts again, RFC 3339 in UTC
 *
 * and `unavailable` when the counters could not be reached (the meter fails
 * closed, so the link was not made). This turns those into what a browser, or
 * anything in front of this server, can act on: 402 with a `Retry-After` of the
 * reset time, and 503. Anything else stays what it was.
 */
import { Code, ConnectError } from "@connectrpc/connect";

/** The answer to give a browser. */
export type Failure = {
  status: number;
  headers: Record<string, string>;
  body: { error: string; resetsAt?: string };
};

/**
 * failure says what to answer for a failed create, or undefined when the
 * failure is not about quota and the caller keeps its own answer.
 *
 * `Retry-After` is the reset time as an HTTP date (RFC 9110 allows a date as
 * well as a number of seconds). It is the time the counter says, copied, not a
 * number of seconds worked out against this server's clock, so a clock that is
 * a little wrong here cannot make a client come back early or late.
 */
export function quotaFailure(error: unknown): Failure | undefined {
  if (!(error instanceof ConnectError)) return undefined;

  if (error.code === Code.ResourceExhausted) {
    // `resource_exhausted` that did not come from the quota block says no more
    // than "too many": 429, with no reset time to give.
    if (error.metadata.get("Quota-Http-Status") !== "402") {
      return { status: 429, headers: {}, body: { error: error.rawMessage } };
    }
    const resetsAt = error.metadata.get("Quota-Resets-At") ?? "";
    const when = Date.parse(resetsAt);
    if (resetsAt === "" || Number.isNaN(when)) {
      // Refused, but with no usable reset time: still a 402, with nothing to wait for.
      return { status: 402, headers: {}, body: { error: error.rawMessage } };
    }
    return {
      status: 402,
      headers: { "retry-after": new Date(when).toUTCString() },
      body: { error: error.rawMessage, resetsAt },
    };
  }

  if (error.code === Code.Unavailable) {
    return { status: 503, headers: {}, body: { error: error.rawMessage } };
  }

  return undefined;
}
