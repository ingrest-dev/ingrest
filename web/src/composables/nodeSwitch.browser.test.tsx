import { useQuery } from "@tanstack/react-query";
import { afterEach, describe, expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { currentNode, LOCAL_NODE, setCurrentNode, useNode } from "./node";
import { useSwitchNode } from "./nodeSwitch";

const seen: string[] = [];

function Probe({ node }: { node: string }) {
  const data = useQuery({
    queryKey: ["probe"],
    queryFn: async () => {
      const asked = currentNode.get();
      await new Promise((r) => setTimeout(r, 20));
      return asked;
    },
    staleTime: Infinity,
  });
  if (data.data) seen.push(`${node}:${data.data}`);
  return <p>{data.data ?? "…"}</p>;
}

function Shell() {
  const node = useNode();
  const switchNode = useSwitchNode();
  return (
    <>
      <button onClick={() => void switchNode("n2")}>switch</button>
      <Probe key={node} node={node} />
    </>
  );
}

afterEach(() => setCurrentNode(LOCAL_NODE));

describe("useSwitchNode", () => {
  it("never shows data of the previous node under the new one", async () => {
    await using screen = await render(<Shell />);
    await expect.element(screen.getByText(LOCAL_NODE)).toBeVisible();
    seen.length = 0;
    await userEvent.click(screen.getByRole("button", { name: "switch" }));
    await expect.element(screen.getByText("n2")).toBeVisible();
    expect(seen.filter((s) => s.startsWith("n2:") && s !== "n2:n2")).toEqual([]);
  });
});
