import { describe, expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { useRoute, useRouter } from "./nav";

function Probe() {
  const route = useRoute();
  const router = useRouter();
  return (
    <>
      <output data-testid="url">{route.fullPath}</output>
      <button onClick={() => void router.patch({ sheet: "a1" })}>open</button>
      <button onClick={() => void router.patch({ sheet: undefined })}>close</button>
      <button
        onClick={() => {
          void router.patch({ sheet: "b2" });
          void router.patch({ settings: "1" });
        }}
      >
        both
      </button>
      <button onClick={() => void router.patch({ settings: undefined }, "#other")}>tab</button>
      <button onClick={() => void router.patch({ sheet: undefined }, "")}>clear</button>
    </>
  );
}

describe("router.patch", () => {
  it("keeps the rest of the query and the hash across a sequence of edits", async () => {
    await using screen = await render(<Probe />, { path: "/x?keep=1#tab" });
    const url = screen.getByTestId("url");
    const step = async (name: string, want: string) => {
      await userEvent.click(screen.getByRole("button", { name }));
      await expect.poll(() => url.element().textContent).toBe(want);
    };
    await expect.poll(() => url.element().textContent).toBe("/x?keep=1#tab");
    await step("open", "/x?keep=1&sheet=a1#tab");
    await step("close", "/x?keep=1#tab");
    await step("both", "/x?keep=1&sheet=b2&settings=1#tab");
    await step("tab", "/x?keep=1&sheet=b2#other");
    await step("clear", "/x?keep=1");
    await step("open", "/x?keep=1&sheet=a1");
  });
});
