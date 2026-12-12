import { describe, expect, it } from "vite-plus/test";
import { render } from "../../../test/render";
import WebhookFields from "./WebhookFields";

describe("WebhookFields", () => {
  it("quotes node-supplied secret and url in the curl command", async () => {
    const secret = "whsec_'; touch /tmp/x; echo '$(id)";
    const url = "https://example.test/hooks/a b;id";
    await using screen = await render(
      <WebhookFields
        url={url}
        setup=""
        ciHint=""
        load={async () => secret}
        rotate={async () => secret}
      />,
    );
    await screen.getByRole("button", { name: "Show" }).click();
    await expect
      .poll(() => screen.container.querySelector("pre, code")?.textContent)
      .toBe(
        `curl -fsS -X POST -H 'X-Ingrest-Token: whsec_'\\''; touch /tmp/x; echo '\\''$(id)' 'https://example.test/hooks/a b;id'`,
      );
  });
});
