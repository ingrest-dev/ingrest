import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useState } from "react";
import { CircleCheck, ExternalLink, Timer, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  cancelPairingCode,
  createPairingCode,
  getPairingCode,
  type PairingCode,
  type PairingStatus,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import CodeView from "@/components/CodeView";
import FormActions from "@/components/FormActions";
import PublicUnreachable from "@/components/settings/PublicUnreachable";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { formatDate } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type LinkProps = {
  code: PairingCode;
  onClose: () => void;
  onAgain: () => void;
  onSettled: () => void;
};

async function pairingStatus(id: string): Promise<PairingStatus> {
  try {
    return (await getPairingCode({ path: { id } })).data;
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) return { status: "expired" };
    throw err;
  }
}

function PairingLink({ code, onClose, onAgain, onSettled }: LinkProps) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { busy, message, run } = useSubmit();
  const status = useQuery({
    queryKey: ["pairing-code", code.id],
    queryFn: () => pairingStatus(code.id),
    initialData: { status: "pending" } as PairingStatus,
    initialDataUpdatedAt: 0,
    refetchInterval: (q) => (q.state.data?.status === "pending" ? 2_000 : false),
  });
  const { status: state, name = "" } = status.data;
  const settle = useEffectEvent((now: PairingStatus["status"]) => {
    if (now === "pending") return;
    onSettled();
    if (now === "used") void qc.invalidateQueries({ queryKey: ["tokens"] });
  });
  useEffect(() => settle(state), [state]);
  const cancel = () =>
    run(async () => {
      await cancelPairingCode({ path: { id: code.id } });
      const { data } = await status.refetch();
      if (data?.status !== "used") onClose();
    });
  return (
    <>
      <SheetHeader>
        <SheetTitle>{t("apiPage.pair.title")}</SheetTitle>
        <SheetDescription>{t("apiPage.pair.linkHint", { address: code.address })}</SheetDescription>
      </SheetHeader>
      <SheetBody className="gap-4 p-5">
        {state === "used" ? (
          <Alert>
            <CircleCheck />
            <AlertTitle>{t("apiPage.pair.connected", { name })}</AlertTitle>
            <AlertDescription>{t("apiPage.pair.connectedHint")}</AlertDescription>
          </Alert>
        ) : state === "expired" ? (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertDescription>{t("apiPage.pair.expired")}</AlertDescription>
          </Alert>
        ) : (
          <>
            <Button className="self-start" nativeButton={false} render={<a href={code.link} />}>
              <ExternalLink />
              {t("apiPage.pair.open")}
            </Button>
            <p className="text-muted-foreground text-sm text-pretty">{t("apiPage.pair.paste")}</p>
            <CodeView text={code.link} lineNumbers={false} wrap maxHeight="none" />
            <p className="text-muted-foreground flex items-start gap-1.5 text-sm">
              <Timer className="mt-0.5 size-3.5 shrink-0" />
              {t("apiPage.pair.expires", { at: formatDate(code.expires_at) })}
            </p>
            <p className="text-muted-foreground flex items-center gap-2 text-sm">
              <Spinner />
              {t("apiPage.pair.waiting")}
            </p>
          </>
        )}
        {message ? (
          <ErrorAlert>{message}</ErrorAlert>
        ) : status.isError ? (
          <ErrorAlert>{describeError(status.error)}</ErrorAlert>
        ) : null}
      </SheetBody>
      <SheetFooter>
        {state === "pending" ? (
          <Button type="button" variant="outline" disabled={busy} onClick={cancel}>
            {t("apiPage.pair.cancel")}
          </Button>
        ) : null}
        {state === "expired" ? (
          <Button type="button" variant="outline" onClick={onAgain}>
            {t("apiPage.pair.again")}
          </Button>
        ) : null}
        <Button type="button" onClick={onClose}>
          {t("common.close")}
        </Button>
      </SheetFooter>
    </>
  );
}

type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };

export default function PairAppSheet({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const { busy, message, run, clear } = useSubmit();
  const [backups, setBackups] = useState(false);
  const [code, setCode] = useState<PairingCode>();
  const [settled, setSettled] = useState(false);
  const [unreachable, setUnreachable] = useState(false);
  const [wasOpen, setWasOpen] = useState(open);
  function reset() {
    setCode(undefined);
    setSettled(false);
    setUnreachable(false);
    clear();
  }
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open && (!code || settled)) {
      setBackups(false);
      reset();
    }
  }
  const close = () => onOpenChange?.(false);
  const submit = () => {
    setUnreachable(false);
    return run(
      async () => {
        const { data } = await withSudo(() =>
          createPairingCode({ body: { backups, origin: location.origin } }),
        );
        setCode(data);
      },
      (e) => {
        if (!(e instanceof ApiError) || e.code !== "no_address") return false;
        setUnreachable(true);
        return true;
      },
    );
  };
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        {code ? (
          <PairingLink
            key={code.id}
            code={code}
            onClose={close}
            onAgain={reset}
            onSettled={() => setSettled(true)}
          />
        ) : (
          <>
            <SheetHeader>
              <SheetTitle>{t("apiPage.pair.title")}</SheetTitle>
              <SheetDescription>{t("apiPage.pair.hint")}</SheetDescription>
            </SheetHeader>
            <SheetBody className="gap-4 p-5">
              <form
                id="pair-app"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
                className="flex flex-col gap-4"
              >
                <label className="flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2.5">
                  <span className="flex flex-1 flex-col gap-0.5">
                    <span className="text-sm font-medium">{t("apiPage.pair.backups")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("apiPage.pair.backupsHint")}
                    </span>
                  </span>
                  <Switch checked={backups} onCheckedChange={setBackups} className="mt-px" />
                </label>
                {unreachable ? <PublicUnreachable /> : null}
                {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              </form>
            </SheetBody>
            <SheetFooter>
              <FormActions form="pair-app" busy={busy} onCancel={close}>
                {t("apiPage.pair.create")}
              </FormActions>
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}
