import {
  addSite,
  edgeGrep,
  edgeHash,
  expect,
  failNext,
  modal,
  onHost,
  type Page,
  removeSite,
  settled,
  test,
  unique,
} from "../lib";

const id = "[0-9a-f-]+";
const visitor = "192.0.2.77";

function probe(domain: string, path: string) {
  return onHost(
    `curl -s -o /dev/null -w '%{http_code}' --interface ${visitor} -H 'Host: ${domain}' http://${visitor}${path}`,
  );
}

function row(page: Page, text: string) {
  return page.getByRole("row").filter({ hasText: text });
}

async function openRule(page: Page, name: string) {
  await row(page, name)
    .filter({ has: page.getByRole("switch") })
    .click();
  const sheet = modal(page, { name: "Edit rule" });
  await expect(page.locator("#sh-name")).toHaveValue(name);
  return sheet;
}

test("shield: rule, enable, site mode, IP block", async ({ page }) => {
  onHost(`ip addr replace ${visitor}/32 dev lo`);
  const domain = `${unique("sh")}.test.lan`;
  const name = unique("rule");
  const first = `/${unique("first")}`;
  const second = `/${unique("second")}`;
  const site = await addSite(page, domain, "Static files");

  await page.goto("/shield#sites");
  const siteRow = row(page, domain);
  await failNext(page, "PUT", new RegExp(`/api/v1/shield/sites/${id}$`));
  await siteRow.getByRole("tab", { name: "Rules", exact: true }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(siteRow.getByRole("tab", { name: "Off", exact: true })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await siteRow.getByRole("tab", { name: "Rules", exact: true }).click();
  await expect(siteRow.getByRole("tab", { name: "Rules", exact: true })).toHaveAttribute(
    "aria-selected",
    "true",
  );

  await page
    .getByRole("tab", { name: /^Rules/ })
    .first()
    .click();
  await page.getByRole("button", { name: "Rule", exact: true }).click();
  const sheet = modal(page, { name: "New rule" });
  await page.locator("#sh-name").fill(name);
  await sheet.getByPlaceholder("/admin").fill(first);
  await page.keyboard.press("Enter");
  await sheet.getByRole("tab", { name: "Selected" }).click();
  await sheet.getByRole("checkbox", { name: domain }).click();
  await failNext(page, "POST", "/shield/rules");
  await sheet.getByRole("button", { name: "Save" }).click();
  await expect(sheet.getByText("injected failure")).toBeVisible();
  await expect(page.locator("#sh-name")).toHaveValue(name);
  await expect(sheet.getByText(first).first()).toBeVisible();
  await sheet.getByRole("button", { name: "Save" }).click();
  await expect(sheet).toBeHidden();
  await expect(row(page, name)).toBeVisible();
  await expect.poll(() => probe(domain, first)).toBe("403");
  expect(probe(domain, second)).toBe("404");

  await page.reload();
  let edit = await openRule(page, name);
  await expect(edit.getByText(first).first()).toBeVisible();
  await expect(edit.getByRole("tab", { name: "Selected" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await expect(edit.getByRole("checkbox", { name: domain })).toBeChecked();
  await edit.getByRole("button", { name: first }).click();
  await edit.getByPlaceholder("/admin").fill(second);
  await page.keyboard.press("Enter");
  await failNext(page, "PUT", new RegExp(`/api/v1/shield/rules/${id}$`));
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit.getByText("injected failure")).toBeVisible();
  await expect(edit.getByText(second).first()).toBeVisible();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(row(page, name).getByText(second)).toBeVisible();
  await expect.poll(() => probe(domain, second)).toBe("403");
  expect(probe(domain, first)).toBe("404");

  await page.reload();
  const applied = edgeHash();
  edit = await openRule(page, name);
  await expect(edit.getByText(second).first()).toBeVisible();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toBeHidden();
  await expect(row(page, name).getByText(second)).toBeVisible();
  expect(edgeHash()).toBe(applied);

  const toggle = row(page, name).getByRole("switch", { name: "Rule enabled" });
  await failNext(page, "PUT", new RegExp(`/api/v1/shield/rules/${id}/enabled$`));
  await toggle.click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(toggle).toBeChecked();
  expect(probe(domain, second)).toBe("403");
  await settled(page, /\/enabled$/, () => toggle.click());
  await expect(toggle).not.toBeChecked();
  await expect.poll(() => probe(domain, second)).toBe("404");
  await page.reload();
  await expect(row(page, name).getByRole("switch", { name: "Rule enabled" })).not.toBeChecked();
  await settled(page, /\/enabled$/, () =>
    row(page, name).getByRole("switch", { name: "Rule enabled" }).click(),
  );
  await expect.poll(() => probe(domain, second)).toBe("403");

  await page.getByRole("tab", { name: "Sites" }).click();
  const logTab = siteRow.getByRole("tab", { name: "Log", exact: true });
  await settled(page, /\/shield\/sites\//, () => logTab.click());
  await expect(logTab).toHaveAttribute("aria-selected", "true");
  await expect.poll(() => probe(domain, second)).toBe("404");
  await page.reload();
  await expect(row(page, domain).getByRole("tab", { name: "Log", exact: true })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await settled(page, /\/shield\/sites\//, () =>
    row(page, domain).getByRole("tab", { name: "Rules", exact: true }).click(),
  );
  await expect.poll(() => probe(domain, second)).toBe("403");

  await page.getByRole("tab", { name: "Events" }).click();
  await expect(row(page, visitor).first()).toBeVisible({ timeout: 30_000 });
  await row(page, visitor).first().click();
  const ip = modal(page, { name: visitor });
  await expect(ip.getByText("Blocklist")).toBeVisible();
  await ip.getByRole("button", { name: "Ban for 24 h" }).click();
  const ask = page.getByRole("alertdialog", { name: `Ban ${visitor}?` });
  await failNext(page, "POST", "/firewall/sets/blocklist/entries");
  await ask.getByRole("button", { name: "Ban for 24 h" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await ask.getByRole("button", { name: "Ban for 24 h" }).click();
  await expect(ask).toBeHidden();
  await expect(page.getByText(`${visitor} banned for 24 h`).first()).toBeVisible();
  await expect(ip.getByRole("button", { name: "Unban" })).toBeVisible();

  await page.reload();
  await row(page, visitor).first().click();
  await expect(ip.getByText(/Shield · until/)).toBeVisible();
  await failNext(page, "DELETE", new RegExp(`/api/v1/firewall/sets/blocklist/entries/${id}$`));
  await ip.getByRole("button", { name: "Unban" }).click();
  await expect(page.getByText("injected failure").first()).toBeVisible();
  await expect(ip.getByRole("button", { name: "Unban" })).toBeVisible();
  await ip.getByRole("button", { name: "Unban" }).click();
  await expect(ip.getByRole("button", { name: "Ban for 24 h" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(ip).toBeHidden();

  await page
    .getByRole("tab", { name: /^Rules/ })
    .first()
    .click();
  edit = await openRule(page, name);
  await edit.getByRole("button", { name: "Delete" }).last().click();
  const del = page.getByRole("alertdialog", { name: "Delete rule?" });
  await failNext(page, "DELETE", new RegExp(`/api/v1/shield/rules/${id}$`));
  await del.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(del.getByText("injected failure")).toBeVisible();
  await del.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(del).toBeHidden();
  await expect(edit).toBeHidden();
  await expect(row(page, name)).toHaveCount(0);
  await expect.poll(() => probe(domain, second)).toBe("404");
  await page.reload();
  await expect(page.getByRole("switch", { name: "Rule enabled" }).first()).toBeAttached();
  await expect(row(page, name)).toHaveCount(0);

  await removeSite(page, site);
  await page.goto("/shield#sites");
  await expect(page.getByRole("tab", { name: "Sites" })).toBeVisible();
  await expect(row(page, domain)).toHaveCount(0);
  expect(edgeGrep(name)).toBe("");
  onHost(`ip addr del ${visitor}/32 dev lo`);
});
