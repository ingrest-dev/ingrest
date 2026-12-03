import { describe, expect, it } from "vite-plus/test";
import PageHeader from "@/components/PageHeader";
import { render } from "../../test/render";

const middle = (r: DOMRect) => (r.top + r.bottom) / 2;

describe("PageHeader", () => {
  it("centres the tag on the title line", async () => {
    await using screen = await render(<PageHeader title="Vulnerabilities" tag="Trivy 0.76.1" />);
    const h1 = screen.container.querySelector("h1")!;
    const text = document.createRange();
    text.selectNodeContents(h1.firstChild!);
    const tag = h1.querySelector("[data-slot=badge]")!.getBoundingClientRect();
    expect(Math.abs(middle(tag) - middle(text.getBoundingClientRect()))).toBeLessThanOrEqual(1);
  });
});
