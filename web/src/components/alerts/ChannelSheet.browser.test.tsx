import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import ChannelSheet from "./ChannelSheet";
import type { AlertChannel, ChannelService } from "@/api/gen";

const field = (key: string, extra: Partial<ChannelService["fields"][number]> = {}) => ({
  key,
  description: `${key} help`,
  required: false,
  secret: false,
  type: "string" as const,
  endpoint: false,
  ...extra,
});

const services: ChannelService[] = [
  {
    scheme: "telegram",
    fields: [
      field("apiurl", { endpoint: true }),
      field("chats", { required: true, type: "list" }),
      field("notification", { type: "bool", default: "Yes" }),
      field("token", { required: true, secret: true }),
    ],
  },
  {
    scheme: "smtp",
    fields: [
      field("host", { required: true, endpoint: true }),
      field("port", { type: "number", default: "25", endpoint: true }),
      field("password", { secret: true }),
      field("fromaddress", { required: true }),
      field("toaddresses", { required: true, type: "list" }),
      field("requirestarttls", { type: "bool", default: "No" }),
    ],
  },
  {
    scheme: "bark",
    fields: [
      field("devicekey", { required: true, secret: true }),
      field("host", { required: true }),
    ],
  },
  {
    scheme: "generic",
    fields: [
      field("url", { required: true, secret: true, endpoint: true }),
      field("token", { secret: true }),
      field("method", { default: "POST" }),
      field("messagekey", { default: "message" }),
    ],
  },
];

let sent: { method: string; path: string; body: Record<string, unknown> }[] = [];

beforeEach(() => {
  sent = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    if (path.endsWith("/alerts/channels/services")) return Response.json({ services });
    if (input.method !== "GET") sent.push({ method: input.method, path, body: await input.json() });
    return Response.json({
      id: "c1",
      name: "x",
      enabled: true,
      has_secret: true,
      rules: 0,
    });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

async function open(channel: AlertChannel | null = null) {
  await page.viewport(1440, 900);
  const screen = await render(<ChannelSheet open channel={channel} />);
  await expect.element(page.getByRole("dialog")).toBeVisible();
  return screen;
}

async function choose(name: RegExp) {
  await page.getByRole("combobox", { name: "Service" }).click();
  await page.getByRole("option", { name }).click();
}

async function save() {
  const before = sent.length;
  await page.getByRole("button", { name: "Save" }).click();
  await vi.waitFor(() => expect(sent.length).toBe(before + 1));
  return sent.at(-1)!;
}

describe("channel sheet", () => {
  it("lists services in library order with hints and search", async () => {
    await using _ = await open();
    await expect.element(page.getByLabelText("Bot token")).not.toBeInTheDocument();
    await expect
      .element(page.getByRole("switch", { name: "Paste a service URL" }))
      .not.toBeInTheDocument();
    await page.getByRole("combobox", { name: "Service" }).click();
    const options = page.getByRole("option");
    await expect
      .poll(() => options.elements().map((o) => o.textContent))
      .toEqual([
        "BarkPush to iPhone through the Bark app",
        "WebhookJSON with the alert to any http or https address",
        "EmailEmail through any SMTP server",
        "TelegramBot message to a chat, channel or forum topic",
      ]);
    await userEvent.fill(page.getByPlaceholder("Search services"), "iphone");
    await expect.poll(() => options.elements().length).toBe(1);
    await page.getByRole("option", { name: /^Bark/ }).click();
    await expect.element(page.getByLabelText("devicekey")).toBeVisible();
  });

  it("says why the service list is missing", async () => {
    vi.stubGlobal("fetch", async () =>
      Response.json({ title: "Internal Server Error", detail: "services broke" }, { status: 500 }),
    );
    await using _ = await open();
    await expect.element(page.getByText("services broke")).toBeVisible();
  });

  it("builds a Telegram channel from the service fields", async () => {
    await using _ = await open();
    await choose(/^Telegram/);
    await userEvent.fill(page.getByLabelText("Bot token"), "1:SECRET");
    await userEvent.fill(page.getByLabelText("Chats"), "-100123:7");
    const req = await save();
    expect(req.method).toBe("POST");
    expect(req.body).toEqual({
      name: "Telegram",
      enabled: true,
      min_severity: "warning",
      service: "telegram",
      fields: { chats: "-100123:7", token: "1:SECRET" },
    });
  });

  it("keeps a stored secret and sends only what the form holds", async () => {
    await using _ = await open({
      id: "c1",
      name: "ops",
      service: "telegram",
      fields: { chats: "42", apiurl: "https://bot.example.com" },
      secret_fields: ["token"],
      has_secret: true,
      enabled: true,
      min_severity: "none",
      rules: 0,
      created_at: "2026-11-24T00:00:00Z",
      updated_at: "2026-11-24T00:00:00Z",
    });
    const token = page.getByLabelText("Bot token");
    await expect.element(token).toHaveValue("");
    await expect.element(token).toHaveAttribute("placeholder", "unchanged");
    await userEvent.fill(page.getByLabelText("Chats"), "43");
    const req = await save();
    expect(req.method).toBe("PUT");
    expect(req.body.fields).toEqual({ chats: "43", apiurl: "https://bot.example.com" });
    expect(req.body.min_severity).toBe("none");
    await expect.element(page.getByRole("combobox", { name: "Service" })).toBeDisabled();
    await expect
      .element(page.getByRole("combobox", { name: "Service" }))
      .toHaveTextContent("Telegram");
  });

  it("removes a stored optional secret only when asked", async () => {
    await using _ = await open({
      id: "c3",
      name: "hook",
      service: "generic",
      fields: { method: "PUT" },
      secret_fields: ["token", "url"],
      has_secret: true,
      host: "hooks.example.com",
      enabled: true,
      min_severity: "critical",
      rules: 0,
      created_at: "2026-11-24T00:00:00Z",
      updated_at: "2026-11-24T00:00:00Z",
    });
    const token = page.getByLabelText(/^Bearer token/);
    const remove = page.getByRole("button", { name: /^Remove · Bearer token/ });
    const keep = page.getByRole("button", { name: /^Keep · Bearer token/ });
    await expect.poll(() => remove.elements().length).toBe(1);
    await remove.click();
    await expect.element(token).toHaveAttribute("placeholder", "removed on save");
    await keep.click();
    await expect.element(token).toHaveAttribute("placeholder", "unchanged");
    expect((await save()).body.fields).toEqual({ method: "PUT" });
    await remove.click();
    expect((await save()).body.fields).toEqual({ method: "PUT", token: "" });
    await userEvent.fill(token, "NEW");
    expect((await save()).body.fields).toEqual({ method: "PUT", token: "NEW" });
    await userEvent.clear(token);
    expect((await save()).body.fields).toEqual({ method: "PUT", token: "" });
    await keep.click();
    expect((await save()).body.fields).toEqual({ method: "PUT" });
    await userEvent.fill(page.getByLabelText(/^Method/), "POST");
    const last = await save();
    expect(last.body.fields).toEqual({ method: "POST" });
    expect(last.body.min_severity).toBe("critical");
  });

  it("names the service of a channel the list does not offer", async () => {
    await using _ = await open({
      id: "c2",
      name: "log",
      service: "logger",
      fields: {},
      secret_fields: [],
      has_secret: true,
      enabled: true,
      min_severity: "none",
      rules: 0,
      created_at: "2026-11-24T00:00:00Z",
      updated_at: "2026-11-24T00:00:00Z",
    });
    const picker = page.getByRole("combobox", { name: "Service" });
    await expect.element(picker).toBeDisabled();
    await expect.element(picker).toHaveTextContent("Logger");
  });

  it("returns to a service with its typed values and sends only that service", async () => {
    await using _ = await open();
    await choose(/^Telegram/);
    await userEvent.fill(page.getByLabelText("Chats"), "42");
    await choose(/^Email/);
    await userEvent.fill(page.getByLabelText("SMTP server"), "mail.example.com");
    await expect.element(page.getByLabelText(/^Port/)).toHaveValue("587");
    await choose(/^Telegram/);
    await expect.element(page.getByLabelText("Chats")).toHaveValue("42");
    await userEvent.fill(page.getByLabelText("Bot token"), "1:x");
    const req = await save();
    expect(req.body.service).toBe("telegram");
    expect(req.body.fields).toEqual({ chats: "42", token: "1:x" });
    await choose(/^Email/);
    await expect.element(page.getByLabelText("SMTP server")).toHaveValue("mail.example.com");
  });

  it("picks another service and builds a webhook from its fields", async () => {
    await using _ = await open();
    await choose(/^Bark/);
    await userEvent.fill(page.getByLabelText("devicekey"), "dk");
    await userEvent.fill(page.getByLabelText("host"), "push.example.com");
    let req = await save();
    expect(req.body).toMatchObject({
      service: "bark",
      fields: { devicekey: "dk", host: "push.example.com" },
    });
    await choose(/^Webhook/);
    await userEvent.fill(page.getByLabelText("URL"), "https://hooks.example.com/in");
    await userEvent.fill(page.getByLabelText(/^Bearer token/), "s3");
    await expect.element(page.getByLabelText(/^Method/)).toHaveAttribute("placeholder", "POST");
    await expect.element(page.getByLabelText(/^Text key/)).not.toBeInTheDocument();
    req = await save();
    expect(req.body).toEqual({
      name: "Webhook",
      enabled: true,
      min_severity: "warning",
      service: "generic",
      fields: { url: "https://hooks.example.com/in", token: "s3" },
    });
  });

  it("subscribes a new channel to warnings and lets every step change it", async () => {
    await using _ = await open();
    await choose(/^Webhook/);
    await userEvent.fill(page.getByLabelText("URL"), "https://hooks.example.com/in");
    const level = (name: string) => page.getByRole("tab", { name, exact: true });
    const hint = page.getByText(/from every rule, except rules limited/);
    const none = page.getByText("Only rules that pick this channel send here.");
    await expect.element(level("Warning+")).toHaveAttribute("aria-selected", "true");
    await expect.element(hint).toBeVisible();
    const steps: [string, string, boolean][] = [
      ["Off", "none", false],
      ["Critical", "critical", true],
      ["All", "info", true],
      ["Warning+", "warning", true],
      ["Off", "none", false],
    ];
    for (const [label, value, subscribed] of steps) {
      await level(label).click();
      await expect.element(level(label)).toHaveAttribute("aria-selected", "true");
      if (subscribed) {
        await expect.element(hint).toBeVisible();
        await expect.element(none).not.toBeInTheDocument();
      } else {
        await expect.element(none).toBeVisible();
        await expect.element(hint).not.toBeInTheDocument();
      }
      expect((await save()).body.min_severity).toBe(value);
    }
  });

  it("sends a pasted URL instead of the fields", async () => {
    await using _ = await open();
    await choose(/^Telegram/);
    await userEvent.fill(page.getByLabelText("Chats"), "42");
    await page.getByRole("switch", { name: "Paste a service URL" }).click();
    await userEvent.fill(page.getByLabelText("Service URL"), "telegram://1:x@telegram?chats=7");
    const req = await save();
    expect(req.body).toEqual({
      name: "Telegram",
      enabled: true,
      min_severity: "warning",
      url: "telegram://1:x@telegram?chats=7",
    });
  });
});
