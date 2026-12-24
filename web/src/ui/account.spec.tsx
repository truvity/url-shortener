import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AccountView } from "./Account.tsx";
import { fetchPerson, parseAccountConfig } from "./account.ts";

const paths = { whoamiPath: "/_session/whoami", signOutPath: "/_session/signout" };

function answer(body: unknown, status = 200): Response {
  return new Response(typeof body === "string" ? body : JSON.stringify(body), { status });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("parseAccountConfig", () => {
  it("takes two same-origin paths", () => {
    expect(parseAccountConfig(JSON.stringify(paths))).toEqual(paths);
  });

  it.each([
    ["absent", undefined],
    ["not JSON", "{"],
    ["half given", JSON.stringify({ whoamiPath: paths.whoamiPath })],
    ["another origin", JSON.stringify({ ...paths, signOutPath: "https://elsewhere.example/x" })],
    ["protocol relative", JSON.stringify({ ...paths, signOutPath: "//elsewhere.example/x" })],
    ["a backslash", JSON.stringify({ ...paths, signOutPath: "/\\elsewhere.example" })],
    ["a script URL", JSON.stringify({ ...paths, signOutPath: "javascript:alert(1)" })],
  ])("is off when %s", (_, text) => {
    expect(parseAccountConfig(text)).toBeUndefined();
  });
});

describe("fetchPerson", () => {
  const stub = (result: Response | Error) => {
    const fetch = vi.fn(() => (result instanceof Error ? Promise.reject(result) : Promise.resolve(result)));
    vi.stubGlobal("fetch", fetch);
    return fetch;
  };

  it("asks with the page's own cookies and takes the name and the e-mail address", async () => {
    const fetch = stub(answer({ sub: "u1", name: "Ada Example", email: "ada@example.com" }));
    expect(await fetchPerson(paths.whoamiPath)).toEqual({
      label: "Ada Example",
      email: "ada@example.com",
    });
    expect(fetch).toHaveBeenCalledWith(
      paths.whoamiPath,
      expect.objectContaining({ credentials: "same-origin", redirect: "error" }),
    );
  });

  it("falls back to the e-mail address, then to nothing", async () => {
    stub(answer({ sub: "u1", name: "", email: "ada@example.com" }));
    expect(await fetchPerson(paths.whoamiPath)).toEqual({ label: "ada@example.com", email: "" });
    stub(answer({ sub: "u1", name: "ada@example.com", email: "ada@example.com" }));
    expect(await fetchPerson(paths.whoamiPath)).toEqual({ label: "ada@example.com", email: "" });
    stub(answer({ sub: "u1", name: "Ada Example" }));
    expect(await fetchPerson(paths.whoamiPath)).toEqual({ label: "Ada Example", email: "" });
    stub(answer({ sub: "u1" }));
    expect(await fetchPerson(paths.whoamiPath)).toEqual({ label: "", email: "" });
  });

  it.each([
    ["signed out", answer({ error: "login_required" }, 401)],
    ["unavailable", answer({ error: "unavailable" }, 503)],
    ["a page instead of JSON", answer("<!doctype html>")],
    ["null", answer(null)],
    ["no subject", answer({ name: "Ada Example" })],
    ["a name that is not text", answer({ sub: "u1", name: { x: 1 } })],
    ["a network error", new TypeError("failed to fetch")],
  ])("is nobody when %s", async (_, result) => {
    stub(result);
    expect(await fetchPerson(paths.whoamiPath)).toBeUndefined();
  });

  // The console is what browser telemetry collects from, so identity must not reach it.
  it("writes nothing to the console, whatever the answer", async () => {
    const spies = (["log", "info", "warn", "error", "debug", "trace"] as const).map((level) =>
      vi.spyOn(console, level),
    );
    for (const result of [
      answer({ sub: "u1", name: "Ada Example", email: "ada@example.com" }),
      answer({ sub: "u1", name: 7, email: "ada@example.com" }),
      new TypeError("failed to fetch"),
    ]) {
      stub(result);
      await fetchPerson(paths.whoamiPath);
    }
    for (const spy of spies) expect(spy).not.toHaveBeenCalled();
  });
});

describe("AccountView", () => {
  const render = (label: string | undefined, email = "") =>
    renderToStaticMarkup(
      <AccountView
        person={label === undefined ? undefined : { label, email }}
        signOutPath={paths.signOutPath}
      />,
    );

  it("shows the name and a link to the sign-out page", () => {
    const html = render("Ada Example");
    expect(html).toContain("Signed in as");
    expect(html).toContain("Ada Example");
    expect(html).toMatch(/<a [^>]*href="\/_session\/signout"[^>]*>Sign out/);
  });

  it("shows the e-mail address beside the name, and no empty line without one", () => {
    expect(render("Ada Example", "ada@example.com")).toContain("ada@example.com");
    expect(render("Ada Example").match(/<p/g)).toHaveLength(1);
  });

  it("renders the name and the e-mail address as text, never as markup", () => {
    const markup = "<img src=x onerror=alert(1)>";
    expect(render(markup, markup)).not.toContain("<img");
  });

  it("shows nothing when nobody is known", () => {
    expect(render(undefined)).toBe("");
  });
});
