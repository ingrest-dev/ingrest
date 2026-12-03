import { DisabledHint } from "@/components/kit/disabled-hint";
import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/kit/badge";
import { Network, Plus, Server, Shield, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createNetwork, deleteNetwork, type NetworkItem } from "@/api/gen";
import RuntimePicker from "@/components/containers/RuntimePicker";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import NetworkSheet from "@/components/containers/NetworkSheet";
import PageHeader from "@/components/PageHeader";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { useRuntimeEvents, runtimeLabel, runtimeNames } from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";
import { useCurrentNode } from "@/composables/node";
import SearchInput from "@/components/SearchInput";

type Runtime = string;
type Props = Record<string, never>;
export default function NetworksPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  useRuntimeEvents();
  const list = useQuery(queries.networks());
  const node = useCurrentNode();
  const items = list.data ?? [];
  const runtimes = runtimeNames(node.data?.runtimes);
  const route = useRoute();
  const router = useRouter();
  const keyOf = (n: NetworkItem) => `${n.runtime}:${n.id.slice(0, 12)}`;
  const [q, setQ] = useState("");
  const filtered = (() => {
    const needle = q.trim().toLowerCase();
    return items.filter(
      (n) =>
        !needle ||
        n.name.toLowerCase().includes(needle) ||
        n.containers.some((c) => c.name.toLowerCase().includes(needle)) ||
        n.subnets.some((s) => s.subnet.includes(needle)),
    );
  })();
  const selectedKey = typeof route.query.n === "string" ? route.query.n : "";
  const selected = items.find((n) => keyOf(n) === selectedKey) ?? null;
  const sheetOpen = !!selected;
  const setSheetOpen = (v: boolean) => {
    if (!v) void router.patch({ n: undefined });
  };
  function openNetwork(n: NetworkItem) {
    void router.patch({ n: keyOf(n) });
  }
  const [createOpen, setCreateOpen] = useState(false);
  const [form, updateForm] = useImmer({
    runtime: "docker" as Runtime,
    name: "",
    subnet: "",
    gateway: "",
    internal: false,
    ipv6: false,
  });
  const [createBusy, setCreateBusy] = useState(false);
  const [createError, setCreateError] = useState("");
  function openCreate() {
    updateForm((d) => {
      Object.assign(d, {
        runtime: runtimes[0] ?? "docker",
        name: "",
        subnet: "",
        gateway: "",
        internal: false,
        ipv6: false,
      });
    });
    setCreateError("");
    setCreateOpen(true);
  }
  async function create() {
    setCreateBusy(true);
    setCreateError("");
    try {
      const res = await createNetwork({
        body: {
          runtime: form.runtime,
          name: form.name.trim(),
          subnet: form.subnet.trim() || undefined,
          gateway: form.gateway.trim() || undefined,
          internal: form.internal,
          ipv6: form.ipv6,
        },
      });
      setCreateOpen(false);
      notifySuccess(
        t("networks.created", {
          name: res.data.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["networks"],
      });
    } catch (err) {
      setCreateError(describeError(err));
    } finally {
      setCreateBusy(false);
    }
  }
  const [removeTarget, setRemoveTarget] = useState<NetworkItem | null>(null);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState("");
  function askRemove(n: NetworkItem) {
    setRemoveTarget(n);
    setRemoveError("");
    setRemoveOpen(true);
  }
  async function remove() {
    const n = removeTarget;
    if (!n) return;
    setRemoveBusy(true);
    setRemoveError("");
    try {
      await deleteNetwork({
        path: {
          id: n.id,
        },
        query: {
          runtime: n.runtime,
        },
      });
      setRemoveOpen(false);
      setSheetOpen(false);
      notifySuccess(
        t("networks.removed", {
          name: n.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["networks"],
      });
    } catch (err) {
      setRemoveError(describeError(err));
    } finally {
      setRemoveBusy(false);
    }
  }
  return (
    <>
      <PageHeader title={t("networks.title")} subtitle={t("networks.subtitle")}>
        <DisabledHint reason={runtimes.length ? undefined : t("dashboard.containers.noRuntime")}>
          <Button disabled={!runtimes.length} onClick={openCreate}>
            <Plus />
            {t("networks.create")}
          </Button>
        </DisabledHint>
      </PageHeader>
      {list.isError && <ErrorAlert>{describeError(list.error)}</ErrorAlert>}
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-full sm:w-[280px]"
          value={q}
          onValueChange={setQ}
          placeholder={t("networks.search")}
        />
        {items.length > 0 && (
          <span className="text-muted-foreground ml-auto text-xs">
            {t("networks.summary", { count: items.length })}
          </span>
        )}
      </div>
      <ListCard>
        <Table className="min-w-[760px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("networks.col.network")}</TableHead>
              <TableHead>{t("networks.subnet")}</TableHead>
              <TableHead>{t("networks.containers")}</TableHead>
              <TableHead className="pr-4">{t("containers.col.runtime")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={4}>
                    <Skeleton className="h-9" />
                  </TableCell>
                </TableRow>
              ))
            ) : !filtered.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4} className="p-0">
                  <EmptyRow>
                    {items.length ? t("networks.emptyFilter") : t("networks.empty")}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              filtered.map((n) => (
                <TableRow
                  key={keyOf(n)}
                  onActivate={() => {
                    openNetwork(n);
                  }}
                  className={cn(["cursor-pointer", keyOf(n) === selectedKey && "bg-muted/50"])}
                >
                  <TableCell className="max-w-[320px] pl-4">
                    <div className="flex min-w-0 items-center gap-3">
                      <span className="bg-muted text-muted-foreground flex size-8 shrink-0 items-center justify-center rounded-lg">
                        {n.driver === "host" ? (
                          <Server className="size-4" />
                        ) : n.internal ? (
                          <Shield className="size-4" />
                        ) : (
                          <Network className="size-4" />
                        )}
                      </span>
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="flex min-w-0 items-center gap-2">
                          <span className="truncate font-mono text-xs font-medium">{n.name}</span>
                          {n.system ? (
                            <Badge variant="outline">{t("networks.system")}</Badge>
                          ) : (
                            n.internal && <Badge variant="outline">internal</Badge>
                          )}
                        </span>
                        <span className="text-muted-foreground truncate text-xs">
                          {n.driver}
                          {n.stack && (
                            <>
                              {" · "}
                              {n.stack}
                            </>
                          )}
                        </span>
                      </div>
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-0.5 font-mono text-xs">
                      <span>{n.subnets.map((s) => s.subnet).join(", ") || "—"}</span>
                      {n.subnets.some((s) => s.gateway) && (
                        <span className="text-muted-foreground">
                          {n.subnets
                            .map((s) => s.gateway)
                            .filter(Boolean)
                            .join(", ")}
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell className="max-w-[280px] truncate">
                    {n.containers.length ? (
                      <span>{n.containers.map((c) => c.name).join(", ")}</span>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                  <TableCell className="pr-4">
                    <span className="flex items-center gap-1.5 text-xs whitespace-nowrap">
                      <RuntimeIcon kind={n.runtime} className="text-muted-foreground size-3.5" />
                      {runtimeLabel(n.runtime)}
                    </span>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      <NetworkSheet
        open={sheetOpen}
        onOpenChange={setSheetOpen}
        network={selected}
        onRemove={askRemove}
      />
      <Sheet open={createOpen} onOpenChange={setCreateOpen}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>{t("networks.create")}</SheetTitle>
            <SheetDescription>{t("networks.createHint")}</SheetDescription>
          </SheetHeader>
          <SheetBody className="gap-4 p-5">
            <form
              id="net-create"
              onSubmit={(e) => {
                e.preventDefault();
                void create();
              }}
            >
              <FieldGroup className="gap-4">
                {runtimes.length > 1 && (
                  <Field>
                    <FieldLabel>{t("containers.col.runtime")}</FieldLabel>
                    <RuntimePicker
                      value={form.runtime}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.runtime = v;
                        })
                      }
                      runtimes={runtimes}
                    />
                  </Field>
                )}
                <Field>
                  <FieldLabel htmlFor="net-name">{t("networks.name")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="net-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    autoComplete="off"
                    required
                    maxLength={128}
                    placeholder="app-net"
                  />
                </Field>
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field>
                    <FieldLabel htmlFor="net-subnet">{t("networks.subnet")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="net-subnet"
                      value={form.subnet}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.subnet = e.target.value;
                        })
                      }
                      autoComplete="off"
                      placeholder="172.30.0.0/16"
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="net-gw">{t("networks.gateway")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="net-gw"
                      value={form.gateway}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.gateway = e.target.value;
                        })
                      }
                      autoComplete="off"
                      placeholder="172.30.0.1"
                      disabled={!form.subnet}
                    />
                  </Field>
                </div>
                <FieldDescription className="-mt-2">{t("networks.subnetHint")}</FieldDescription>
                <Field orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor="net-internal">Internal</FieldLabel>
                    <FieldDescription>{t("networks.internalHint")}</FieldDescription>
                  </FieldContent>
                  <Switch
                    id="net-internal"
                    checked={form.internal}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.internal = v;
                      })
                    }
                  />
                </Field>
                <Field orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor="net-v6">IPv6</FieldLabel>
                  </FieldContent>
                  <Switch
                    id="net-v6"
                    checked={form.ipv6}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.ipv6 = v;
                      })
                    }
                  />
                </Field>
              </FieldGroup>
            </form>
            {createError && <ErrorAlert>{createError}</ErrorAlert>}
          </SheetBody>
          <SheetFooter>
            <FormActions
              form="net-create"
              busy={createBusy}
              disabled={!form.name.trim()}
              onCancel={() => setCreateOpen(false)}
            >
              {t("common.create")}
            </FormActions>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        icon={Trash2}
        title={t("networks.removeTitle", {
          name: removeTarget?.name ?? "",
        })}
        busy={removeBusy}
        error={removeError}
        onConfirm={remove}
      />
    </>
  );
}
