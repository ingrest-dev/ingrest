import { useTranslation } from "react-i18next";
import { Toggle } from "@/components/kit/toggle";
import VolumeModeToggle from "./VolumeModeToggle";
import { useImmer } from "use-immer";
import { useState, useEffect, useEffectEvent, useRef } from "react";
import { tx } from "@/i18n";
import { asSuggestions } from "@/composables/suggest";
import SuggestInput from "@/components/SuggestInput";
import SearchSelect from "@/components/SearchSelect";
import RuntimePicker from "@/components/containers/RuntimePicker";
import {
  blankForm,
  fill,
  numberErrors,
  toBody,
  type Restart,
} from "@/components/containers/containerForm";
import { runtimeNames } from "@/components/containers/ctr";
import {
  ArrowRight,
  Lock,
  LockOpen,
  Plus,
  SquareTerminal,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContainer,
  getContainerForm,
  planContainer,
  recreateContainer,
  type FormPlan,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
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
import { Switch } from "@/components/ui/switch";
import ConfirmDialog from "@/components/ConfirmDialog";
import { useDirtyClose } from "@/composables/dirtyClose";
import { describeError, fieldErrors } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { imageRef } from "./image";
import { useCurrentNode } from "@/composables/node";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  replace?: string;
  image?: string;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onDone?: (name: string) => void };
export default function ContainerFormSheet({
  replace,
  image,
  open = false,
  onOpenChange,
  onDone,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const uid = useRef(0);
  const nextId = () => ++uid.current;
  const [form, updateForm] = useImmer(blankForm());
  const setOpen = (v: boolean) => onOpenChange?.(v);
  const { asking, setAsking, mark, request, discard } = useDirtyClose(setOpen, form);
  const [markTick, setMarkTick] = useState(0);
  const [mode, setMode] = useState<"form" | "compose">("form");
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [busy, setBusy] = useState(false);
  const [submitError, setSubmitError] = useState("");
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [jobId, setJobId] = useState<string>();
  const [jobStatus, setJobStatus] = useState("");
  const node = useCurrentNode(open);
  const networks = useQuery({
    ...queries.networks(),
    enabled: open,
  });
  const volumes = useQuery({
    ...queries.volumes(),
    enabled: open,
  });
  const runtimes = runtimeNames(node.data?.runtimes);
  const restartOptions = (
    [
      "no",
      "unless-stopped",
      "always",
      ...(form.restart === "on-failure" ? ["on-failure"] : []),
    ] as Restart[]
  ).map((v) => ({
    value: v,
    label: v,
  }));
  const modeOptions = [
    {
      value: "form" as const,
      label: t("containers.form.modeForm"),
    },
    {
      value: "compose" as const,
      label: "Compose",
    },
  ];
  const networkOptions = (networks.data ?? [])
    .filter((n) => n.runtime === form.runtime && n.name !== "none")
    .map((n) => n.name);
  const volumeNames = (volumes.data ?? [])
    .filter((v) => v.runtime === form.runtime && !v.anonymous)
    .map((v) => v.name);
  const volumeSuggestions = asSuggestions(volumeNames);
  const defaultName = (() => {
    const repo = imageRef(form.image.trim()).split("/").pop() ?? "";
    return repo.split(":")[0] || "app";
  })();
  async function init() {
    setMode("form");
    setSubmitError("");
    setErrors({});
    setJobId(undefined);
    setJobStatus("");
    setPlan(undefined);
    setLoadError("");
    if (replace) {
      setLoading(true);
      try {
        const { data } = await withSudo(() =>
          getContainerForm({
            path: {
              id: replace!,
            },
          }),
        );
        updateForm((d) => {
          Object.assign(d, fill(data.form, nextId));
        });
      } catch (err) {
        setLoadError(describeError(err));
      } finally {
        setLoading(false);
      }
      return;
    }
    const d = (await qc.fetchQuery(queries.containerSettings()).catch(() => undefined))?.defaults;
    updateForm((draft) => {
      Object.assign(draft, blankForm(), {
        runtime: runtimes[0] ?? "docker",
        image: image ?? "",
        restart: (d?.restart as Restart) || "unless-stopped",
        network: d?.network ?? "",
        cpus: d?.cpus ? String(d.cpus) : "",
        memory: d?.memory ?? "",
        pids: d?.pids ? String(d.pids) : "",
        ports: [
          {
            id: nextId(),
            host: "",
            ctr: "",
            proto: "tcp",
          },
        ],
        env: [
          {
            id: nextId(),
            k: "",
            v: "",
            secret: false,
            stored: false,
          },
        ],
        vols: [
          {
            id: nextId(),
            src: "",
            dst: "",
            ro: false,
          },
        ],
      });
    });
  }
  const [seenRuntimes, setSeenRuntimes] = useState(node.data?.runtimes);
  if (seenRuntimes !== node.data?.runtimes) {
    setSeenRuntimes(node.data?.runtimes);
    if (!replace && runtimes.length && !runtimes.includes(form.runtime))
      updateForm((d) => {
        d.runtime = runtimes[0]!;
      });
  }
  const [plan, setPlan] = useState<FormPlan>();
  const [planning, setPlanning] = useState(false);
  const planTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const planSeq = useRef(0);
  useEffect(() => () => clearTimeout(planTimer.current), []);
  async function start() {
    await init();
    setMarkTick((n) => n + 1);
  }
  const markNow = useEffectEvent(() => mark());
  useEffect(() => {
    if (markTick) markNow();
  }, [markTick]);
  function closeRequest(value: boolean) {
    if (jobId) onOpenChange?.(value);
    else request(value);
  }
  const startEvent = useEffectEvent(() => void start());
  useEffect(() => {
    if (open) startEvent();
  }, [open]);
  function checkNumbers() {
    const found = Object.entries(numberErrors(form));
    setErrors(
      Object.fromEntries(
        found.map(([field, code]) => [field, tx(`containers.form.invalid.${code}`)]),
      ),
    );
    return found.length === 0;
  }
  async function runPlan() {
    if (!form.image.trim()) {
      setPlan(undefined);
      setErrors({});
      return;
    }
    if (!checkNumbers()) {
      setPlan(undefined);
      return;
    }
    const seq = ++planSeq.current;
    setPlanning(true);
    try {
      const res = (
        await planContainer({
          body: toBody(form),
          query: replace
            ? {
                replace: replace,
              }
            : undefined,
        })
      ).data;
      if (seq !== planSeq.current) return;
      setPlan(res);
      setErrors({});
    } catch (err) {
      if (seq !== planSeq.current) return;
      setPlan(undefined);
      const fe = fieldErrors(err);
      setErrors(
        Object.keys(fe.fields).length
          ? fe.fields
          : {
              _: fe.message,
            },
      );
    } finally {
      if (seq === planSeq.current) setPlanning(false);
    }
  }
  const firstForm = useRef(true);
  const schedulePlan = useEffectEvent(() => {
    clearTimeout(planTimer.current);
    if (!open || loading || jobId) return;
    planTimer.current = setTimeout(() => void runPlan(), 400);
  });
  useEffect(() => {
    if (firstForm.current) {
      firstForm.current = false;
      return;
    }
    schedulePlan();
  }, [form]);
  function rowError(prefix: string, i: number) {
    const hit = Object.entries(errors).find(([k]) => k.startsWith(`${prefix}[${i}]`));
    return hit?.[1];
  }
  const imageHint = (() => {
    if (errors.image) return "";
    if (!form.image.trim()) return t("containers.form.imageHint");
    if (!plan) return "";
    return plan.image_local ? t("containers.form.imageLocal") : t("containers.form.imagePull");
  })();
  const otherError = (() => {
    const known = [
      "image",
      "name",
      "network",
      "memory",
      "site",
      "site.domain",
      "site.port",
      "runtime",
      "ports",
    ];
    return (
      Object.entries(errors).find(
        ([k]) => !known.includes(k) && !/^(ports|env|volumes)\[/.test(k),
      )?.[1] ?? ""
    );
  })();
  async function submit() {
    clearTimeout(planTimer.current);
    if (!checkNumbers()) return;
    setBusy(true);
    setSubmitError("");
    try {
      const body = toBody(form);
      const res = replace
        ? await withSudo(() =>
            recreateContainer({
              path: {
                id: replace!,
              },
              body,
            }),
          )
        : await withSudo(() =>
            createContainer({
              body,
            }),
          );
      setJobId(res.data.job_id);
    } catch (err) {
      const fe = fieldErrors(err);
      if (Object.keys(fe.fields).length) setErrors(fe.fields);
      setSubmitError(fe.message || Object.values(fe.fields)[0] || "");
    } finally {
      setBusy(false);
    }
  }
  function finished(status: string) {
    setJobStatus(status);
    void qc.invalidateQueries({
      queryKey: ["containers"],
    });
    void qc.invalidateQueries({
      queryKey: ["images"],
    });
    if (status === "succeeded") {
      void qc.invalidateQueries({
        queryKey: ["sites"],
      });
      onDone?.(toBody(form).name ?? defaultName);
    }
  }
  const addPort = () => {
    const id = nextId();
    updateForm((d) => {
      d.ports.push({
        id,
        host: "",
        ctr: "",
        proto: "tcp",
      });
    });
  };
  const addEnv = () => {
    const id = nextId();
    updateForm((d) => {
      d.env.push({
        id,
        k: "",
        v: "",
        secret: false,
        stored: false,
      });
    });
  };
  const addVol = () => {
    const id = nextId();
    updateForm((d) => {
      d.vols.push({
        id,
        src: "",
        dst: "",
        ro: false,
      });
    });
  };
  function remove<
    T extends {
      id: number;
    },
  >(list: T[], id: number) {
    list.splice(
      list.findIndex((x) => x.id === id),
      1,
    );
  }
  const publicPorts = (plan?.warnings ?? []).length > 0;
  return (
    <>
      <Sheet open={open} onOpenChange={closeRequest}>
        <SheetContent size="md">
          <SheetHeader className="flex-row items-start gap-3">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <SheetTitle>
                {replace
                  ? t("containers.form.recreateTitle", {
                      name: form.name || replace,
                    })
                  : t("containers.form.title")}
              </SheetTitle>
              <SheetDescription>
                {replace ? t("containers.form.recreateHint") : t("containers.form.hint")}
              </SheetDescription>
            </div>
            {!jobId && (
              <SegmentedControl value={mode} onValueChange={setMode} options={modeOptions} />
            )}
          </SheetHeader>
          <SheetBody>
            {loading ? (
              <SkeletonRows count={5} className="gap-3 p-5" row="h-12" />
            ) : loadError ? (
              <ErrorAlert className="m-5 w-auto">{loadError}</ErrorAlert>
            ) : jobId ? (
              <div className="p-5">
                <JobLog jobId={jobId} maxHeight="60vh" onFinished={finished} />
              </div>
            ) : mode === "compose" ? (
              <div className="p-5">
                {!plan && Object.keys(errors).length > 0 && (
                  <ErrorAlert className="mb-3">{Object.values(errors)[0]}</ErrorAlert>
                )}
                <CodeView
                  text={plan?.compose ?? ""}
                  title="compose.yaml"
                  maxHeight="none"
                  empty={t("containers.form.composeEmpty")}
                />
                <p className="text-muted-foreground mt-2 text-sm">
                  {t("containers.form.composeHint", {
                    ph: "${KEY}",
                  })}
                </p>
              </div>
            ) : (
              <form
                id="ctr-form"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
                className="flex flex-col gap-5 p-5"
              >
                <div className="grid gap-3 sm:grid-cols-[1fr_200px]">
                  <Field data-invalid={!!errors.image || undefined}>
                    <FieldLabel htmlFor="ctr-image">{t("containers.form.image")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ctr-image"
                      value={form.image}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.image = e.target.value;
                        })
                      }
                      placeholder="ghcr.io/org/app:tag"
                      autoComplete="off"
                      spellCheck="false"
                      aria-invalid={!!errors.image}
                    />
                    {errors.image ? (
                      <FieldError>{errors.image}</FieldError>
                    ) : (
                      imageHint && <FieldDescription>{imageHint}</FieldDescription>
                    )}
                  </Field>
                  <Field data-invalid={!!errors.name || undefined}>
                    <FieldLabel htmlFor="ctr-name">{t("networks.name")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ctr-name"
                      value={form.name}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.name = e.target.value;
                        })
                      }
                      placeholder={defaultName}
                      autoComplete="off"
                      spellCheck="false"
                      aria-invalid={!!errors.name}
                    />
                    {errors.name && <FieldError>{errors.name}</FieldError>}
                  </Field>
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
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
                      disabled={!!replace}
                    />
                  </Field>
                  <Field>
                    <FieldLabel>Restart</FieldLabel>
                    <SegmentedControl
                      value={form.restart}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.restart = v;
                        })
                      }
                      options={restartOptions}
                      className="w-full"
                    />
                  </Field>
                </div>
                <section className="flex flex-col gap-2">
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-semibold">{t("containers.form.ports")}</span>
                    <Button type="button" variant="outline" onClick={addPort}>
                      <Plus />
                      {t("containers.form.addPort")}
                    </Button>
                  </div>
                  {form.ports.map((p, i) => (
                    <div key={p.id} className="flex flex-col gap-1">
                      <div className="flex items-center gap-2">
                        <Input
                          value={p.host}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.ports[i]!.host = e.target.value;
                            })
                          }
                          placeholder={t("containers.form.hostPort")}
                          aria-label={t("containers.form.hostPort")}
                          autoComplete="off"
                          className="flex-1 font-mono"
                        />
                        <ArrowRight className="text-muted-foreground size-3.5 shrink-0" />
                        <Input
                          value={p.ctr}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.ports[i]!.ctr = e.target.value;
                            })
                          }
                          placeholder="8080"
                          aria-label={t("containers.form.containerPort")}
                          inputMode="numeric"
                          autoComplete="off"
                          className="flex-1 font-mono"
                        />
                        <Button
                          type="button"
                          variant="outline"
                          onClick={() => {
                            updateForm((d) => {
                              d.ports[i]!.proto = p.proto === "tcp" ? "udp" : "tcp";
                            });
                          }}
                          className="w-16 shrink-0 font-mono"
                        >
                          {p.proto}
                        </Button>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          aria-label={t("common.delete")}
                          onClick={() => {
                            updateForm((d) => {
                              remove(d.ports, p.id);
                            });
                          }}
                          className="shrink-0"
                        >
                          <Trash2 />
                        </Button>
                      </div>
                      {rowError("ports", i) && (
                        <span className="text-destructive text-xs">{rowError("ports", i)}</span>
                      )}
                    </div>
                  ))}
                  {errors.ports && <span className="text-destructive text-xs">{errors.ports}</span>}
                </section>
                <section className="flex flex-col gap-3 rounded-lg border p-4">
                  <div className="flex items-start gap-3">
                    <div className="flex min-w-0 flex-1 flex-col">
                      <span className="text-sm font-semibold">{t("containers.form.site")}</span>
                      <span className="text-muted-foreground text-sm">
                        {t("containers.form.siteHint")}
                      </span>
                    </div>
                    <Switch
                      checked={form.site}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.site = v;
                        })
                      }
                      aria-label={t("containers.form.site")}
                    />
                  </div>
                  {form.site && (
                    <div className="grid gap-3 sm:grid-cols-[1fr_160px]">
                      <Field data-invalid={!!(errors["site.domain"] || errors.site) || undefined}>
                        <FieldLabel htmlFor="ctr-domain">{t("containers.form.domain")}</FieldLabel>
                        <Input
                          className="font-mono"
                          id="ctr-domain"
                          value={form.domain}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.domain = e.target.value;
                            })
                          }
                          placeholder="app.example.com"
                          autoComplete="off"
                        />
                        {(errors["site.domain"] || errors.site) && (
                          <FieldError>{errors["site.domain"] || errors.site}</FieldError>
                        )}
                      </Field>
                      <Field data-invalid={!!errors["site.port"] || undefined}>
                        <FieldLabel htmlFor="ctr-site-port">
                          {t("containers.form.upstreamPort")}
                        </FieldLabel>
                        <Input
                          className="font-mono"
                          id="ctr-site-port"
                          value={form.sitePort}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.sitePort = e.target.value;
                            })
                          }
                          placeholder={form.ports.find((p) => p.ctr)?.ctr || "8080"}
                          inputMode="numeric"
                        />
                        {errors["site.port"] && <FieldError>{errors["site.port"]}</FieldError>}
                      </Field>
                    </div>
                  )}
                </section>
                <section className="flex flex-col gap-2">
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-semibold">{t("containers.form.env")}</span>
                    <Button type="button" variant="outline" onClick={addEnv}>
                      <Plus />
                      {t("containers.form.addEnv")}
                    </Button>
                  </div>
                  {form.env.map((e, i) => (
                    <div key={e.id} className="flex flex-col gap-1">
                      <div className="flex items-center gap-2">
                        <Input
                          value={e.k}
                          onChange={(ev) =>
                            updateForm((d) => {
                              d.env[i]!.k = ev.target.value;
                            })
                          }
                          placeholder="KEY"
                          aria-label={t("containers.form.envKey")}
                          autoComplete="off"
                          spellCheck="false"
                          className="w-[38%] font-mono"
                        />
                        {!e.secret && e.v.includes("\n") ? (
                          <Textarea
                            value={e.v}
                            onChange={(ev) =>
                              updateForm((d) => {
                                d.env[i]!.v = ev.target.value;
                              })
                            }
                            rows={3}
                            aria-label={t("containers.form.envValue")}
                            spellCheck="false"
                            className="flex-1 font-mono"
                          />
                        ) : (
                          <Input
                            value={e.v}
                            onChange={(ev) =>
                              updateForm((d) => {
                                d.env[i]!.v = ev.target.value;
                              })
                            }
                            type={e.secret ? "password" : "text"}
                            placeholder={e.stored ? t("containers.form.secretStored") : "value"}
                            aria-label={t("containers.form.envValue")}
                            autoComplete="new-password"
                            spellCheck="false"
                            className="flex-1 font-mono"
                          />
                        )}
                        <Toggle
                          variant="outline"
                          size="icon"
                          title={t("containers.form.secret")}
                          aria-label={t("containers.form.secret")}
                          pressed={e.secret}
                          onPressedChange={(secret) => {
                            updateForm((d) => {
                              d.env[i]!.secret = secret;
                            });
                          }}
                          className="shrink-0"
                        >
                          {e.secret ? <Lock /> : <LockOpen />}
                        </Toggle>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          aria-label={t("common.delete")}
                          onClick={() => {
                            updateForm((d) => {
                              remove(d.env, e.id);
                            });
                          }}
                          className="shrink-0"
                        >
                          <Trash2 />
                        </Button>
                      </div>
                      {rowError("env", i) && (
                        <span className="text-destructive text-xs">{rowError("env", i)}</span>
                      )}
                    </div>
                  ))}
                </section>
                <section className="flex flex-col gap-2">
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-semibold">{t("containers.form.volumes")}</span>
                    <Button type="button" variant="outline" onClick={addVol}>
                      <Plus />
                      {t("containers.form.addVolume")}
                    </Button>
                  </div>
                  {form.vols.map((v, i) => (
                    <div key={v.id} className="flex flex-col gap-1">
                      <div className="flex items-center gap-2">
                        <SuggestInput
                          mono
                          value={v.src}
                          onValueChange={(src) =>
                            updateForm((d) => {
                              d.vols[i]!.src = src;
                            })
                          }
                          options={volumeSuggestions}
                          placeholder={t("containers.form.volumeSource")}
                          aria-label={t("containers.form.volumeSource")}
                          className="flex-1"
                        />
                        <ArrowRight className="text-muted-foreground size-3.5 shrink-0" />
                        <Input
                          value={v.dst}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.vols[i]!.dst = e.target.value;
                            })
                          }
                          placeholder="/data"
                          aria-label={t("containers.form.volumeTarget")}
                          autoComplete="off"
                          className="flex-1 font-mono"
                        />
                        <VolumeModeToggle
                          ro={v.ro}
                          onChange={(ro) => {
                            updateForm((d) => {
                              d.vols[i]!.ro = ro;
                            });
                          }}
                        />
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          aria-label={t("common.delete")}
                          onClick={() => {
                            updateForm((d) => {
                              remove(d.vols, v.id);
                            });
                          }}
                          className="shrink-0"
                        >
                          <Trash2 />
                        </Button>
                      </div>
                      {rowError("volumes", i) && (
                        <span className="text-destructive text-xs">{rowError("volumes", i)}</span>
                      )}
                    </div>
                  ))}
                </section>
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field data-invalid={!!errors.network || undefined}>
                    <FieldLabel>{t("containers.form.network")}</FieldLabel>
                    <SearchSelect
                      value={form.network || "_"}
                      options={[
                        {
                          value: "_",
                          label: t("containers.form.networkDefault"),
                        },
                        ...networkOptions.map((n) => ({
                          value: n,
                          label: n,
                        })),
                      ]}
                      onValueChange={(v) => {
                        updateForm((d) => {
                          d.network = v === "_" ? "" : String(v);
                        });
                      }}
                    />
                    {errors.network && <FieldError>{errors.network}</FieldError>}
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="ctr-cmd">{t("containers.form.command")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ctr-cmd"
                      value={form.command}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.command = e.target.value;
                        })
                      }
                      placeholder={t("containers.form.commandHint")}
                      autoComplete="off"
                      spellCheck="false"
                    />
                  </Field>
                </div>
                <div className="grid grid-cols-3 gap-3">
                  <Field>
                    <FieldLabel htmlFor="ctr-cpu">CPU</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ctr-cpu"
                      value={form.cpus}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.cpus = e.target.value;
                        })
                      }
                      placeholder="1"
                      inputMode="decimal"
                    />
                    {errors.cpus && <FieldError>{errors.cpus}</FieldError>}
                  </Field>
                  <Field data-invalid={!!errors.memory || undefined}>
                    <FieldLabel htmlFor="ctr-mem">{t("containers.form.memory")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ctr-mem"
                      value={form.memory}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.memory = e.target.value;
                        })
                      }
                      placeholder="512m"
                    />
                    {errors.memory && <FieldError>{errors.memory}</FieldError>}
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="ctr-pids">PIDs</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ctr-pids"
                      value={form.pids}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.pids = e.target.value;
                        })
                      }
                      placeholder="512"
                      inputMode="numeric"
                    />
                    {errors.pids && <FieldError>{errors.pids}</FieldError>}
                  </Field>
                </div>
                {publicPorts && (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertDescription>
                      {(plan?.warnings ?? []).map((w) => (
                        <span key={w}>{w}</span>
                      ))}
                    </AlertDescription>
                  </Alert>
                )}
                {(otherError || errors._) && <ErrorAlert>{otherError || errors._}</ErrorAlert>}
              </form>
            )}
          </SheetBody>
          <SheetFooter>
            <span className="text-muted-foreground mr-auto flex items-center gap-1.5 font-mono text-xs">
              <SquareTerminal className="size-3.5" />
              {replace
                ? `PUT /api/v1/containers/${form.name || replace}`
                : "POST /api/v1/containers"}
              {planning && <Spinner className="size-3" />}
            </span>
            {submitError && (
              <span className="text-destructive w-full text-xs sm:order-first sm:w-auto">
                {submitError}
              </span>
            )}
            {jobId ? (
              <>
                <Button
                  variant="outline"
                  onClick={() => {
                    onOpenChange?.(false);
                  }}
                >
                  {t("common.close")}
                </Button>
                {jobStatus && jobStatus !== "succeeded" && (
                  <Button
                    onClick={() => {
                      setJobId(undefined);
                    }}
                  >
                    {t("containers.form.back")}
                  </Button>
                )}
              </>
            ) : (
              <>
                <Button
                  variant="outline"
                  onClick={() => {
                    onOpenChange?.(false);
                  }}
                >
                  {t("common.cancel")}
                </Button>
                <Button
                  disabled={busy || loading || !!loadError || !form.image.trim()}
                  onClick={() => void submit()}
                >
                  {busy && <Spinner />}
                  {replace ? t("containers.form.recreate") : t("containers.form.create")}
                </Button>
              </>
            )}
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title={t("common.unsavedTitle")}
        message={t("common.unsavedText")}
        action={t("common.dontSave")}
        onConfirm={discard}
      />
    </>
  );
}
