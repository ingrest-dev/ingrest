import { createDownloadLink } from "@/api/gen";
import { withNode } from "@/composables/node";

export async function startDownload(path: string, name = "") {
  const to = new URL(withNode(path), location.origin);
  const { data } = await createDownloadLink({ body: { path: to.pathname + to.search } });
  const a = document.createElement("a");
  a.href = data.url;
  a.download = name;
  a.rel = "noopener";
  document.body.appendChild(a);
  a.click();
  a.remove();
}
