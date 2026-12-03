import { useTranslation } from "react-i18next";
import { useState } from "react";
import { CircleCheck, Timer } from "lucide-react";
import type { NodeJoinCode, NodeItem } from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Alert, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { formatDate } from "@/composables/datetime";
import { useNodes } from "@/composables/nodeSwitch";

type Props = {
  code: NodeJoinCode;
  nodeId?: string;
  onDone?: () => void;
};

type Seen = Record<string, { online: boolean; fingerprint: string; since: string }>;

function seen(items: NodeItem[]): Seen {
  return Object.fromEntries(
    items.map((n) => [
      n.id,
      { online: n.online, fingerprint: n.fingerprint ?? "", since: n.connected_at ?? "" },
    ]),
  );
}

function joined(items: NodeItem[] | undefined, base: Seen | undefined, name: string, id?: string) {
  if (!items || !base) return undefined;
  return items.find((n) => {
    if (!n.remote || !n.online) return false;
    if (!id) return n.name === name && !(n.id in base);
    const was = base[n.id];
    return (
      n.id === id &&
      (!was?.online ||
        was.fingerprint !== (n.fingerprint ?? "") ||
        was.since !== (n.connected_at ?? ""))
    );
  });
}

export default function JoinCodeView({ code, nodeId, onDone }: Props) {
  const { t } = useTranslation();
  const nodes = useNodes(3_000);
  const [base, setBase] = useState<Seen>();
  if (!base && nodes.data && nodes.isFetchedAfterMount) setBase(seen(nodes.data));
  const node = joined(nodes.data, base, code.name, nodeId);
  const command = `ingrest node join ${code.code}`;
  return (
    <>
      <SheetHeader>
        <SheetTitle>
          {nodeId
            ? t("nodes.join.reconnectTitle", { name: code.name })
            : t("nodes.join.title", { name: code.name })}
        </SheetTitle>
        <SheetDescription>{t("nodes.join.hint", { address: code.address })}</SheetDescription>
      </SheetHeader>
      <SheetBody className="gap-4 p-5">
        <CodeView text={command} language="bash" lineNumbers={false} wrap maxHeight="none" />
        <p className="text-muted-foreground text-sm text-pretty">{t("nodes.join.paste")}</p>
        <p className="text-muted-foreground flex items-start gap-1.5 text-sm">
          <Timer className="mt-0.5 size-3.5 shrink-0" />
          {t("nodes.join.expires", { at: formatDate(code.expires_at) })}
        </p>
        {node ? (
          <Alert>
            <CircleCheck />
            <AlertTitle>{t("nodes.join.connected", { name: node.name })}</AlertTitle>
            {node.version ? (
              <AlertDescription>
                {t("nodes.join.connectedText", { version: node.version })}
              </AlertDescription>
            ) : null}
          </Alert>
        ) : (
          <p className="text-muted-foreground flex items-center gap-2 text-sm">
            <Spinner />
            {t("nodes.join.waiting")}
          </p>
        )}
      </SheetBody>
      <SheetFooter>
        <Button type="button" variant={node ? "default" : "outline"} onClick={onDone}>
          {t("common.close")}
        </Button>
      </SheetFooter>
    </>
  );
}
