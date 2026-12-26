import { describe, expect, it } from "vitest";
import {
  PASSAGE_MAX,
  passagePrompt,
  toolbarPlace,
} from "../../src/web/areas/documents/passage";

describe("passagePrompt", () => {
  it("quotes the passage line by line under the document's name", () => {
    expect(passagePrompt(" Net 30.\n\nLate fees apply. ", "contract.md")).toBe(
      "About this passage from “contract.md”:\n\n> Net 30.\n>\n> Late fees apply.\n\n",
    );
  });
  it("cuts a long passage, never between a pair's halves", () => {
    const text = passagePrompt("😀".repeat(PASSAGE_MAX + 10), "a.md");
    const quote = text.split("\n\n")[1]!.slice(2);
    expect([...quote]).toHaveLength(PASSAGE_MAX);
    expect(quote.endsWith("😀…")).toBe(true);
  });
});

describe("toolbarPlace", () => {
  const frame = { left: 100, top: 0, right: 700, bottom: 3000 },
    size = { width: 120, height: 36 },
    view = { width: 1280, height: 800 };
  it("sits above the first line, centred on the selection", () => {
    expect(
      toolbarPlace(
        [
          { left: 300, top: 300, right: 500, bottom: 320 },
          { left: 120, top: 324, right: 200, bottom: 344 },
        ],
        frame,
        size,
        view,
      ),
    ).toEqual({ x: 250, y: 256, side: "above" });
  });
  it("stays inside the text's box", () => {
    expect(
      toolbarPlace(
        [{ left: 100, top: 300, right: 110, bottom: 320 }],
        frame,
        size,
        view,
      ).x,
    ).toBe(100);
    expect(
      toolbarPlace(
        [{ left: 690, top: 300, right: 700, bottom: 320 }],
        frame,
        size,
        view,
      ).x,
    ).toBe(580);
  });
  it("goes under the last line when there's no room above", () => {
    expect(
      toolbarPlace(
        [{ left: 300, top: 20, right: 400, bottom: 40 }],
        frame,
        size,
        view,
      ),
    ).toEqual({ x: 290, y: 48, side: "below" });
  });
  it("goes under on a touch screen, unless there's no room there", () => {
    const line = [{ left: 300, top: 300, right: 400, bottom: 320 }];
    expect(toolbarPlace(line, frame, size, view, true).side).toBe("below");
    expect(
      toolbarPlace(
        [{ left: 300, top: 760, right: 400, bottom: 780 }],
        frame,
        size,
        view,
        true,
      ).side,
    ).toBe("above");
  });
  it("anchors to the lines in view of a selection taller than it", () => {
    expect(
      toolbarPlace(
        [
          { left: 120, top: -400, right: 600, bottom: -380 },
          { left: 120, top: 200, right: 600, bottom: 220 },
        ],
        frame,
        size,
        view,
      ).y,
    ).toBe(156);
  });
});
