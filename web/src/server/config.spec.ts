import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterAll, describe, expect, it } from "vitest";

import { read } from "./config.ts";

const dir = mkdtempSync(join(tmpdir(), "web-config-"));
afterAll(() => rmSync(dir, { recursive: true, force: true }));

function load(account: unknown): ReturnType<typeof read> {
  const path = join(dir, "web.json");
  writeFileSync(
    path,
    JSON.stringify({
      listen: { address: ":8080" },
      probes: { address: ":8081" },
      urls: { address: "http://urls:8080" },
      assets: { directory: "/app/assets" },
      ...(account === undefined ? {} : { account }),
    }),
  );
  return read(path);
}

const paths = { whoamiPath: "/_session/whoami", signOutPath: "/_session/signout" };

describe("account", () => {
  it("is optional", () => {
    expect(load(undefined).account).toBeUndefined();
  });

  it("takes two paths on the page's own origin", () => {
    expect(load(paths).account).toEqual(paths);
  });

  it.each([
    ["empty", {}],
    ["only whoami", { whoamiPath: paths.whoamiPath }],
    ["only sign-out", { signOutPath: paths.signOutPath }],
    ["another origin", { ...paths, whoamiPath: "https://elsewhere.example/whoami" }],
    ["protocol relative", { ...paths, signOutPath: "//elsewhere.example/signout" }],
    ["a double slash", { ...paths, signOutPath: "/a//b" }],
    ["a backslash", { ...paths, signOutPath: "/\\elsewhere.example" }],
    ["a relative path", { ...paths, signOutPath: "signout" }],
    ["a query", { ...paths, signOutPath: "/signout?x=1" }],
    ["an unknown key", { ...paths, logoutPath: "/x" }],
  ])("is refused: %s", (_, account) => {
    expect(() => load(account)).toThrow();
  });
});
