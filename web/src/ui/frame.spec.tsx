/** The frame, the page header, the states of a view and the table, as markup. */
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { when } from "./format.ts";
import { Frame, PageHeader } from "./Frame.tsx";
import { LinkTable } from "./LinkTable.tsx";
import { Empty, Failed, Loading } from "./states.tsx";

const nothing = () => undefined;

describe("the frame", () => {
  const html = renderToStaticMarkup(
    <Frame account={null}>
      <PageHeader title="Link limit" help="What it is for." parent={{ href: "/", name: "Short links" }} />
    </Frame>,
  );

  it("has one main landmark, reached by a first link that skips to it", () => {
    expect(html.match(/<main/g)).toHaveLength(1);
    expect(html).toContain('id="main-content"');
    expect(html.indexOf('href="#main-content"')).toBeLessThan(html.indexOf("<header"));
  });

  it("names the page once, says what it is for, and links to its parent by name", () => {
    expect(html.match(/<h1/g)).toHaveLength(1);
    expect(html).toContain("What it is for.");
    expect(html).toMatch(/href="\/"[^>]*>← (<!-- -->)?Short links</);
  });
});

describe("the states of a view", () => {
  it("announces loading", () => {
    expect(renderToStaticMarkup(<Loading what="the links" />)).toMatch(/role="status".*Loading/);
  });

  it("announces a failure and offers another try", () => {
    const html = renderToStaticMarkup(<Failed message="The list could not be read." onRetry={nothing} />);
    expect(html).toContain('role="alert"');
    expect(html).toContain("Try again");
  });

  it("says what would fill an empty list", () => {
    const html = renderToStaticMarkup(<Empty title="No short links yet">Make the first one.</Empty>);
    expect(html).toContain("Make the first one.");
    expect(html).not.toContain('role="alert"');
  });
});

describe("the table of links", () => {
  const html = renderToStaticMarkup(
    <LinkTable
      rows={[
        {
          key: "abc12345",
          longUrl: "https://example.com/a",
          clicks: 3,
          createdAt: null,
          deleted: false,
        },
      ]}
      onRetire={nothing}
    />,
  );

  it("has column headings, and each button says which link it retires", () => {
    for (const heading of ["Short", "Target", "Clicks", "Created", "Actions"]) {
      expect(html).toContain(heading);
    }
    expect(html).toContain('aria-label="Retire /r/abc12345"');
  });
});

describe("an instant", () => {
  it("has its month as a word, and a dash when there is none", () => {
    expect(when("2027-03-04T12:00:00.000Z", "en-GB")).toContain("Mar");
    expect(when(null)).toBe("—");
  });
});
