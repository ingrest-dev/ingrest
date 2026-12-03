import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";
import { page as browser, userEvent } from "vite-plus/test/browser";
import FilePager, { lastPage, storedPageSize, type PageSize } from "@/components/files/FilePager";
import { render } from "../../../test/render";

function Pager({ total }: { total: number }) {
  const [page, setPage] = useState(0);
  const [size, setSize] = useState<PageSize>(100);
  return (
    <>
      <FilePager
        total={total}
        page={page}
        size={size}
        onPage={setPage}
        onSize={(s) => {
          setSize(s);
          setPage(0);
        }}
      />
      <output>{`${page}:${size}`}</output>
    </>
  );
}

describe("FilePager", () => {
  it("walks pages and changes the page size", async () => {
    await using screen = await render(<Pager total={1234} />);
    const state = () => screen.container.querySelector("output")!.textContent;
    const prev = screen.getByRole("button", { name: "Previous page" });
    const next = screen.getByRole("button", { name: "Next page" });
    await expect.element(screen.getByText("1–100 of 1234")).toBeVisible();
    await expect.element(prev).toBeDisabled();
    for (let i = 0; i < 12; i++) await next.click();
    expect(state()).toBe("12:100");
    await expect.element(next).toBeDisabled();
    await expect.element(screen.getByText("1201–1234 of 1234")).toBeVisible();
    await userEvent.click(screen.getByRole("combobox", { name: "Entries per page" }));
    await userEvent.click(browser.getByRole("option", { name: "500 per page" }));
    expect(state()).toBe("0:500");
    await expect.element(screen.getByText("1–500 of 1234")).toBeVisible();
  });

  it("hides paging for a short folder", async () => {
    await using screen = await render(<Pager total={40} />);
    expect(screen.container.querySelectorAll("button")).toHaveLength(0);
  });

  it("clamps pages and falls back to the default size", () => {
    expect([lastPage(0, 100), lastPage(100, 100), lastPage(101, 100)]).toEqual([0, 0, 1]);
    localStorage.setItem("ingrest.files.pageSize", "300");
    expect(storedPageSize()).toBe(100);
    localStorage.setItem("ingrest.files.pageSize", "500");
    expect(storedPageSize()).toBe(500);
    localStorage.removeItem("ingrest.files.pageSize");
  });
});
