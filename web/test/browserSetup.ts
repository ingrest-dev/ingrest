import { beforeEach, vi } from "vite-plus/test";
import { commands, userEvent } from "vite-plus/test/browser";

declare module "vite-plus/test/browser" {
  interface BrowserCommands {
    resetPointer: () => Promise<void>;
    keys: (text: string) => Promise<void>;
  }
}

beforeEach(async () => {
  await commands.resetPointer();
});

const waitFor = vi.waitFor;
vi.waitFor = (callback, options) =>
  waitFor(callback, typeof options === "number" ? options : { timeout: 5000, ...options });

userEvent.keyboard = (text) => commands.keys(text);
