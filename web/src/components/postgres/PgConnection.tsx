import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Check, Copy, Eye, EyeOff, Info } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { getPgConnection, getPgPassword, type PgEndpoint } from "@/api/gen";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifyError, writeText } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { psqlCommand, maskPassword, withPassword } from "./pg";

type Props = {
  instanceId: string;
  database: string;
  role?: string;
  password?: string;
  created?: boolean;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function PgConnection({
  instanceId,
  database,
  role: roleProp = "",
  password = "",
  created = false,
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const query = useQuery({
    queryKey: ["pg-connection", instanceId, database, roleProp],
    queryFn: async () =>
      (
        await getPgConnection({
          path: {
            id: instanceId,
          },
          query: {
            database: database,
            role: roleProp,
          },
        })
      ).data.endpoints,
    enabled: open && !!instanceId,
  });
  const [picked, setMode] = useState<PgEndpoint["mode"]>("container");
  const [secret, setSecret] = useState("");
  const [revealed, setRevealed] = useState(false);
  const [loading, setLoading] = useState(false);
  const [copied, setCopied] = useState("");
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      setSecret(password);
      setRevealed(created && !!password);
      setCopied("");
    }
  }
  const eps = query.data;
  const mode = eps?.length && !eps.some((e) => e.mode === picked) ? eps[0]!.mode : picked;
  const modeOptions = (query.data ?? []).map((e) => ({
    value: e.mode,
    label: t(`postgres.conn.modes.${e.mode}`),
  }));
  const endpoint = query.data?.find((e) => e.mode === mode);
  const role = roleProp || database;
  const masked = "••••••••••••";
  const url = (() => {
    const e = endpoint;
    if (!e) return "";
    if (!secret) return e.url;
    return revealed ? withPassword(e.url, secret) : maskPassword(e.url, masked);
  })();
  const rows = (() => {
    const e = endpoint;
    if (!e) return [];
    const full = secret ? withPassword(e.url, secret) : e.url;
    const out = [
      {
        k: "DATABASE_URL",
        v: url,
        copy: full,
      },
      {
        k: t("postgres.conn.host"),
        v: `${e.host}:${e.port}`,
        copy: `${e.host}:${e.port}`,
      },
      {
        k: t("postgres.conn.user"),
        v: role,
        copy: role,
      },
      {
        k: t("postgres.conn.password"),
        v: secret ? (revealed ? secret : masked) : t("postgres.conn.passwordHidden"),
        copy: secret,
        secret: true,
      },
      {
        k: "psql",
        v: psqlCommand(url),
        copy: psqlCommand(full),
      },
    ];
    if (e.note)
      out.push({
        k: t("postgres.conn.tunnel"),
        v: e.note,
        copy: e.note,
      });
    return out;
  })();
  async function reveal() {
    if (secret) {
      setRevealed(!revealed);
      return;
    }
    setLoading(true);
    try {
      const { data } = await withSudo(() =>
        getPgPassword({
          path: {
            id: instanceId,
            role: role,
          },
        }),
      );
      setSecret(data.password);
      setRevealed(true);
    } catch (err) {
      notifyError(err);
    } finally {
      setLoading(false);
    }
  }
  async function copy(k: string, v: string) {
    if (await writeText(v)) {
      setCopied(k);
      setTimeout(() => {
        setCopied((c) => (c === k ? "" : c));
      }, 1500);
    }
  }
  const title = created
    ? t("postgres.conn.createdTitle", {
        name: database,
      })
    : t("postgres.conn.title", {
        name: database,
      });
  const body = (
    <>
      {created && password ? (
        <Alert variant="warning">
          <Eye />
          <AlertDescription>{t("postgres.conn.shownOnce")}</AlertDescription>
        </Alert>
      ) : null}
      {query.isError ? <ErrorAlert>{describeError(query.error)}</ErrorAlert> : null}
      {query.isPending ? (
        <Skeleton className="h-48" />
      ) : endpoint ? (
        <div className="flex min-w-0 flex-col gap-3">
          {modeOptions.length > 1 ? (
            <Select value={mode} onValueChange={setMode}>
              <SelectTrigger className="w-full sm:w-64" aria-label={t("postgres.conn.mode")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {modeOptions.map((o) => (
                  <SelectItem key={o.value} value={o.value}>
                    {o.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : null}
          {rows.map((r) => (
            <div key={r.k} className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{r.k}</span>
              <div className="bg-muted/50 flex min-w-0 items-center gap-1 rounded-md border py-1 pr-1 pl-3">
                <code
                  title={r.secret && !revealed ? undefined : r.v}
                  className="min-w-0 flex-1 truncate font-mono text-xs leading-7"
                >
                  {r.v}
                </code>
                {r.secret ? (
                  <Button
                    variant="ghost"
                    size="icon"
                    title={revealed ? t("auth.hidePassword") : t("auth.showPassword")}
                    disabled={loading}
                    onClick={reveal}
                  >
                    {loading ? <Spinner swap /> : revealed ? <EyeOff /> : <Eye />}
                  </Button>
                ) : null}
                {r.copy ? (
                  <Button
                    variant="ghost"
                    size="icon"
                    title={t("common.copy")}
                    onClick={() => {
                      void copy(r.k, r.copy);
                    }}
                  >
                    {copied === r.k ? <Check className="text-success" /> : <Copy />}
                  </Button>
                ) : null}
              </div>
            </div>
          ))}
          <p className="text-muted-foreground flex items-start gap-1.5 text-sm">
            <Info className="mt-0.5 size-3.5 shrink-0" />
            {t(`postgres.conn.notes.${mode}`)}
          </p>
        </div>
      ) : null}
    </>
  );
  if (!created)
    return (
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          <SheetHeader>
            <SheetTitle>{title}</SheetTitle>
            <SheetDescription>{t("postgres.conn.hint")}</SheetDescription>
          </SheetHeader>
          <SheetBody className="gap-4 p-5">{body}</SheetBody>
        </SheetContent>
      </Sheet>
    );
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[600px]">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{t("postgres.conn.hint")}</DialogDescription>
        </DialogHeader>
        {body}
        <DialogFooter>
          <Button
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.close")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
