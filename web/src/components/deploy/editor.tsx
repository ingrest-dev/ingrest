import { type ElementType, createContext, use, useState } from "react";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import {
  FolderTree,
  GitBranch,
  KeyRound,
  Layers,
  Lock,
  LockOpen,
  Package,
  TrainFront,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  checkAppSource,
  createAppKey,
  detectAppSource,
  type App,
  type AppCheckOutBody,
  type AppDetectOutBody,
  type Certificate,
} from "@/api/gen";
import { certCovers, certDomains } from "@/components/certs/cert";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import ProviderIcon from "@/components/deploy/ProviderIcon";
import {
  envInput,
  formatMemory,
  nameFromImage,
  nameFromUrl,
  type Builder,
  type EnvRow,
  type Provider,
} from "@/components/deploy/app";
import {
  applyDetection,
  blankAppForm,
  buildSpec,
  routeRow,
  volumeRow,
  type Auth,
  type Runtime,
  type Trigger,
} from "@/components/deploy/appForm";
import { describeError, notifyError } from "@/composables/feedback";
import { queries } from "@/queries";
export { changedPaths } from "@/lib/changes";

export type AppForm = ReturnType<typeof blankAppForm>;

export function initialForm(a: App | undefined, runtimes: Runtime[]): AppForm {
  const f = blankAppForm();
  f.runtime = runtimes[0] ?? "";
  if (!a) {
    if (f.provider === "github") f.auth = "github_app";
    return f;
  }
  const s = a.spec;
  return Object.assign(f, {
    name: a.name,
    provider: s.source.provider,
    auth: s.source.auth,
    publicKey: a.deploy_key ?? "",
    hostKey: a.host_key ?? "",
    trigger: s.source.trigger ?? f.trigger,
    branch: s.source.branch ?? "",
    root: s.source.root ?? "",
    paths: s.source.paths ?? [],
    submodules: !!s.source.submodules,
    lfs: !!s.source.lfs,
    builder: s.build.builder,
    dockerfile: s.build.dockerfile || "Dockerfile",
    target: s.build.target ?? "",
    install: s.build.install ?? "",
    command: s.build.command ?? "",
    output: s.build.output || "dist",
    image: (s.build.builder === "static" && s.build.image) || "node:26.14.0-alpine",
    prebuilt: s.build.builder === "image" ? (s.build.image ?? "") : "",
    imageTrigger: s.source.trigger === "manual" ? "manual" : "webhook",
    url: s.source.url ?? "",
    start: s.run.start ?? "",
    bres: s.build.cpu ? String(s.build.cpu) : "0",
    buildTimeout: String(s.build.timeout ?? 30),
    noCache: !!s.build.no_cache,
    port: s.run.port ? String(s.run.port) : "",
    health: s.run.health ?? "",
    healthTimeout: String(s.run.health_timeout ?? 60),
    release: s.run.release ?? "",
    strategy: s.run.strategy ?? "zero",
    cpu: s.run.cpu ? String(s.run.cpu) : "0",
    mem: s.run.memory ? String(s.run.memory) : "0",
    runtime: s.run.runtime ?? f.runtime,
    network: s.run.network ?? "",
    domain: s.run.domain ?? "",
    spa: s.run.spa ?? false,
    keep: s.run.keep ?? 5,
    autoRollback: !!s.run.auto_rollback,
    previews: !!s.preview?.enabled,
    previewDomain: s.preview?.domain ?? "",
    previewDays: s.preview?.days || 7,
    previewLimit: s.preview?.limit || 5,
    previewForks: !!s.preview?.forks,
    previewDatabase: !!s.preview?.database,
    previewCertificate: s.preview?.certificate ?? "",
    previewBranches: s.preview?.branches ?? [],
    previewAllow: s.preview?.allow ?? [],
    previewPassword: !!s.preview?.password,
    previewPasswordSet: !!s.preview?.password,
    previewSecret: "",
    tls: !!s.run.tls,
    certificate: s.run.certificate ?? "",
    compose: s.build.compose || f.compose,
    profiles: s.build.profiles ?? [],
    hostAccess: !!s.run.host_access,
    extVolumes: s.run.external_volumes ?? undefined,
    extNetworks: s.run.external_networks ?? undefined,
    service: s.run.service ?? "",
    routes: (s.run.routes ?? []).map((r) =>
      routeRow({ path: r.path, service: r.service, port: String(r.port) }),
    ),
    volumes: (s.run.volumes ?? []).map((v) =>
      volumeRow({
        name: v.name,
        path: v.path,
        ro: !!v.read_only,
      }),
    ),
  });
}

function sourceKeyOf(f: Pick<AppForm, "url" | "auth" | "token" | "branch" | "trigger">) {
  return JSON.stringify([f.url, f.auth, f.token, f.branch, f.trigger]);
}

function GitHubMark({ className }: { className?: string }) {
  return <ProviderIcon provider="github" className={className} />;
}

function DockerMark({ className }: { className?: string }) {
  return <RuntimeIcon kind="docker" className={className} />;
}

type Options = {
  app?: App;
  runtimes: Runtime[];
  enabled: boolean;
};
export function useAppForm({ app, runtimes, enabled }: Options) {
  const { t } = useTranslation();
  const isNew = !app;
  const [f, updateF] = useImmer(() => initialForm(app, runtimes));
  const prebuilt = f.builder === "image";
  const [nameTouched, setNameTouched] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const sourceKey = sourceKeyOf(f);
  const [checked, setChecked] = useState<{
    key: string;
    out?: AppCheckOutBody;
    skip: boolean;
  }>({ key: "", skip: false });
  const check = checked.key === sourceKey ? checked.out : undefined;
  const checkSkip = checked.key === sourceKey && checked.skip;
  const [checking, setChecking] = useState(false);
  const [keyBusy, setKeyBusy] = useState(false);
  const [detection, setDetection] = useState<AppDetectOutBody>();
  const [detecting, setDetecting] = useState(false);
  function setUrl(url: string) {
    let auth = f.auth;
    let newKey = false;
    if (url.trim().startsWith("https://") && auth === "key") auth = "token";
    else if (auth === "github_app" && !url.trim().startsWith("https://github.com/") && url.trim())
      auth = url.trim().startsWith("https:") ? "token" : "key";
    else if (/^(git@|ssh:\/\/)/.test(url.trim()) && auth !== "key") {
      auth = "key";
      newKey = true;
    }
    const host = /github\.com/.test(url)
      ? "github"
      : /gitlab\./.test(url)
        ? "gitlab"
        : /gitea|forgejo|codeberg/.test(url)
          ? "gitea"
          : /bitbucket\.org/.test(url)
            ? "bitbucket"
            : "";
    updateF((d) => {
      d.url = url;
      if (isNew && !nameTouched) d.name = nameFromUrl(url);
      d.auth = auth;
      if (host && isNew) d.provider = host as Provider;
    });
    if (newKey) void ensureKey(false, auth);
  }
  async function ensureKey(force = false, auth = f.auth) {
    if (auth !== "key" || keyBusy || (f.publicKey && !force)) return;
    setKeyBusy(true);
    try {
      const res = await createAppKey();
      updateF((d) => {
        d.keyId = res.data.key_id;
        d.publicKey = res.data.public_key;
      });
      setChecked((c) => ({ ...c, out: undefined }));
    } catch (err) {
      notifyError(err);
    } finally {
      setKeyBusy(false);
    }
  }
  function pickRepo(repo: { clone_url: string; default_branch: string }) {
    setUrl(repo.clone_url);
    if (f.trigger !== "tag")
      updateF((d) => {
        d.branch = repo.default_branch;
      });
  }
  const ghRepo =
    f.auth === "github_app"
      ? (/^https:\/\/github\.com\/([^/]+\/[^/]+?)(?:\.git)?\/?$/.exec(f.url.trim())?.[1] ?? "")
      : "";
  const ghBranches = useQuery({
    ...queries.githubBranches(ghRepo),
    enabled: enabled && !!ghRepo,
    retry: false,
  });
  const ghBranchSelect = f.trigger !== "tag" && !!ghRepo && !!ghBranches.data?.length;
  const ghBranchList = [...new Set([f.branch, ...(ghBranches.data ?? [])].filter(Boolean))];
  const branchOptions = [
    ...new Set([...(check?.branches ?? []), ...(ghRepo ? (ghBranches.data ?? []) : [])]),
  ];
  function setAuth(v: Auth) {
    updateF((d) => {
      d.auth = v;
    });
    if (v === "key") void ensureKey(false, v);
  }
  const providers: {
    value: Provider;
    label: string;
    sub: string;
  }[] = [
    {
      value: "github",
      label: "GitHub",
      sub: t("deploy.form.providerSub.github"),
    },
    {
      value: "gitlab",
      label: "GitLab",
      sub: t("deploy.form.providerSub.gitlab"),
    },
    {
      value: "gitea",
      label: "Gitea · Forgejo",
      sub: t("deploy.form.providerSub.gitea"),
    },
    {
      value: "bitbucket",
      label: "Bitbucket",
      sub: t("deploy.form.providerSub.bitbucket"),
    },
    {
      value: "git",
      label: t("deploy.form.anyGit"),
      sub: t("deploy.form.providerSub.git"),
    },
  ];
  function setProvider(p: Provider) {
    updateF((d) => {
      d.provider = p;
    });
    let auth = f.auth;
    if (p === "git" && auth === "token") auth = "key";
    if (p !== "github" && auth === "github_app") auth = "token";
    if (p === "github" && isNew && !f.url.trim()) auth = "github_app";
    if (auth !== f.auth) setAuth(auth);
  }
  const authOptions = [
    ...(f.provider === "github"
      ? [
          {
            value: "github_app" as Auth,
            label: "GitHub App",
            icon: GitHubMark,
          },
        ]
      : []),
    {
      value: "key" as Auth,
      label: t("deploy.form.auth.key"),
      icon: KeyRound,
    },
    {
      value: "token" as Auth,
      label: t("deploy.form.auth.token"),
      icon: Lock,
    },
    {
      value: "none" as Auth,
      label: t("deploy.form.auth.none"),
      icon: LockOpen,
    },
  ];
  const urlPlaceholder = (() => {
    const host = {
      github: "github.com",
      gitlab: "gitlab.com",
      gitea: "git.example.com",
      bitbucket: "bitbucket.org",
      git: "git.example.com",
    }[f.provider];
    return f.auth === "key" ? `git@${host}:org/repo.git` : `https://${host}/org/repo.git`;
  })();
  const tokenHint = t(`deploy.form.tokenHint.${f.provider}`);
  const imageTriggerOptions = [
    {
      value: "webhook" as const,
      label: t("deploy.triggerMode.webhook"),
    },
    {
      value: "manual" as const,
      label: t("deploy.triggerMode.manual"),
    },
  ];
  const triggerOptions = [
    {
      value: "branch" as Trigger,
      label: t("deploy.triggerMode.branch"),
    },
    {
      value: "tag" as Trigger,
      label: t("deploy.triggerMode.tag"),
    },
    {
      value: "manual" as Trigger,
      label: t("deploy.triggerMode.manual"),
    },
  ];
  const savedBranch = app?.spec.source.trigger === "tag" ? "" : (app?.spec.source.branch ?? "");
  function setTrigger(v: Trigger) {
    const old = f.trigger;
    updateF((d) => {
      d.trigger = v;
      if (v === "tag" && old !== "tag") d.branch = "v*";
      else if (v !== "tag" && old === "tag") d.branch = check?.default || savedBranch;
    });
    if (v !== "tag" && old === "tag" && !check?.default && !savedBranch)
      void runCheck({ trigger: v, branch: "" });
  }
  const builders: {
    value: Builder;
    label: string;
    sub: string;
    icon: ElementType;
  }[] = [
    {
      value: "railpack",
      label: "Railpack",
      sub: t("deploy.form.builderSub.railpack"),
      icon: TrainFront,
    },
    {
      value: "dockerfile",
      label: "Dockerfile",
      sub: t("deploy.form.builderSub.dockerfile"),
      icon: DockerMark,
    },
    {
      value: "static",
      label: t("deploy.kind.static"),
      sub: t("deploy.form.builderSub.static"),
      icon: FolderTree,
    },
    {
      value: "compose",
      label: "Compose",
      sub: t("deploy.form.builderSub.compose"),
      icon: Layers,
    },
  ];
  const isStatic = f.builder === "static";
  const isCompose = f.builder === "compose";
  const originOptions = [
    {
      value: "git",
      label: t("deploy.form.originGit"),
      icon: GitBranch,
    },
    {
      value: "image",
      label: t("deploy.form.originImage"),
      icon: Package,
    },
  ];
  const originLocked = !isNew && app?.kind === "static";
  function setOrigin(v: string) {
    if (v === "image") {
      updateF((d) => {
        d.builder = "image";
      });
      if (!f.prebuilt.trim() && isNew)
        updateF((d) => {
          d.port = "80";
        });
    } else if (prebuilt) {
      updateF((d) => {
        d.builder = "railpack";
      });
    }
  }
  function setPrebuilt(image: string) {
    updateF((d) => {
      d.prebuilt = image;
      if (isNew && !nameTouched && prebuilt) d.name = nameFromImage(image);
    });
  }
  function builderLocked(b: Builder) {
    return (
      !isNew &&
      ((b === "static") !== (app?.kind === "static") ||
        (b === "compose") !== (app?.kind === "compose"))
    );
  }
  const bresOptions = [
    {
      value: "0",
      label: t("deploy.noLimit"),
    },
    {
      value: "1",
      label: "1 CPU · 1 GB",
    },
    {
      value: "2",
      label: "2 CPU · 2 GB",
    },
    {
      value: "4",
      label: "4 CPU · 4 GB",
    },
  ];
  const cpuOptions = (() => {
    const vals = ["0.5", "1", "2", "4"];
    if (f.cpu !== "0" && !vals.includes(f.cpu)) vals.push(f.cpu);
    return [
      {
        value: "0",
        label: t("deploy.noLimit"),
      },
      ...vals.map((v) => ({
        value: v,
        label: v,
      })),
    ];
  })();
  const memOptions = (() => {
    const vals = ["512", "1024", "2048", "4096"];
    if (f.mem !== "0" && !vals.includes(f.mem)) vals.push(f.mem);
    return [
      {
        value: "0",
        label: t("deploy.noLimit"),
      },
      ...vals
        .sort((a, b) => Number(a) - Number(b))
        .map((v) => ({
          value: v,
          label: formatMemory(Number(v)),
        })),
    ];
  })();
  const strategies = [
    {
      value: "zero" as const,
      label: t("deploy.strategy.zero"),
      sub: t("deploy.form.strategyZero"),
    },
    {
      value: "recreate" as const,
      label: t("deploy.strategy.recreate"),
      sub: t("deploy.form.strategyRecreate"),
    },
  ];
  const networks = useQuery({
    ...queries.networks(),
    enabled,
  });
  const networkOptions = (networks.data ?? [])
    .filter(
      (n) => n.runtime === (f.runtime || runtimes[0]) && n.name !== "none" && n.name !== "host",
    )
    .map((n) => n.name);
  const certificates = useQuery({
    ...queries.certificates(),
    enabled,
  });
  const usable = (c: Certificate) => c.status !== "revoked" && c.status !== "failed";
  const domainCerts = (() => {
    const d = f.domain.trim().toLowerCase();
    return (certificates.data ?? []).filter((c) => usable(c) && d && certCovers(c, d));
  })();
  const previewCerts = (() => {
    const d = `x.${f.previewDomain.trim().toLowerCase()}`;
    return (certificates.data ?? []).filter(
      (c) =>
        usable(c) &&
        f.previewDomain.trim() &&
        certDomains(c).some((n) => n.startsWith("*.")) &&
        certCovers(c, d),
    );
  })();
  const domainOk = /^[a-z0-9-]+(\.[a-z0-9-]+)+$/i.test(f.domain.trim());
  const previewExample = `${f.name || "app"}-pr-12.${f.previewDomain.trim() || "preview.example.com"}`;
  const [newHostKey, setNewHostKey] = useState("");
  function trustHostKey() {
    const hostKey = newHostKey;
    updateF((d) => {
      d.hostKey = hostKey;
    });
    setNewHostKey("");
    void runCheck({ hostKey });
  }
  async function runCheck(over: Partial<typeof f> = {}) {
    const ff = { ...f, ...over };
    setChecking(true);
    try {
      const res = await checkAppSource({
        body: {
          source: buildSpec(ff).source,
          app_id: app?.id,
          key_id: ff.auth === "key" ? ff.keyId || undefined : undefined,
          token: ff.auth === "token" ? ff.token || undefined : undefined,
          host_key: ff.hostKey || undefined,
        },
      });
      const data = res.data;
      if (data.host_key_changed) setNewHostKey(data.host_key ?? "");
      else {
        setNewHostKey("");
        if (data.host_key)
          updateF((d) => {
            d.hostKey = data.host_key ?? d.hostKey;
          });
      }
      let branch = ff.branch;
      if (data.ok && ff.trigger !== "tag" && !data.branches.includes(ff.branch) && data.default) {
        branch = data.default;
        updateF((d) => {
          d.branch = branch;
        });
      }
      setChecked({ key: sourceKeyOf({ ...ff, branch }), out: data, skip: false });
      return { ok: data.ok, branch };
    } catch (err) {
      setChecked({
        key: sourceKeyOf(ff),
        out: {
          ok: false,
          error: describeError(err),
          branches: [],
          tags: [],
          found: false,
        },
        skip: false,
      });
      return { ok: false, branch: ff.branch };
    } finally {
      setChecking(false);
    }
  }
  const statusToken = (f.auth === "key" || f.auth === "none") && f.provider !== "git";
  const sourceReady = prebuilt
    ? !!f.prebuilt.trim() && /^[a-z0-9][a-z0-9-]{0,39}$/.test(f.name)
    : !!f.url.trim() &&
      /^[a-z0-9][a-z0-9-]{0,39}$/.test(f.name) &&
      (f.auth !== "key" || !!f.publicKey) &&
      (f.auth !== "token" || !!f.token || !!app?.has_token);
  function addVolume() {
    if (!f.volumes.length && f.strategy === "zero")
      updateF((d) => {
        d.strategy = "recreate";
      });
    updateF((d) => {
      d.volumes.push(volumeRow());
    });
  }
  function volumeError(i: number) {
    return Object.entries(errors).find(([k]) => k.startsWith(`spec.run.volumes[${i}]`))?.[1];
  }
  function err(key: string) {
    return errors[key];
  }
  function fieldError(prefix: string) {
    return Object.entries(errors).find(([k]) => k.startsWith(prefix))?.[1];
  }
  const pathsError = fieldError("spec.source.paths");
  async function runDetect(branch: string) {
    const ff = { ...f, branch };
    const key = `${ff.url}#${ff.branch}#${ff.root}`;
    if (detection?.ref === key || detecting) return;
    setDetecting(true);
    try {
      const { data } = await detectAppSource({
        body: {
          source: buildSpec(ff).source,
          ref: ff.branch,
          key_id: f.auth === "key" ? f.keyId || undefined : undefined,
          token: f.auth === "token" ? f.token || undefined : undefined,
          host_key: f.hostKey || undefined,
        },
      });
      const prev = detection?.ok ? detection : undefined;
      setDetection({
        ...data,
        ref: key,
      });
      if (!data.ok) return;
      updateF((d) => applyDetection(d, data, prev));
    } catch (err) {
      setDetection({
        ok: false,
        error: describeError(err),
        items: [],
        lfs: false,
        ref: key,
      });
    } finally {
      setDetecting(false);
    }
  }
  return {
    app,
    runtimes,
    isNew,
    f,
    updateF,
    prebuilt,
    nameTouched,
    setNameTouched,
    errors,
    setErrors,
    sourceKey,
    check,
    checkSkip,
    checked,
    setChecked,
    checking,
    keyBusy,
    detection,
    detecting,
    setUrl,
    ensureKey,
    pickRepo,
    ghRepo,
    ghBranches,
    ghBranchSelect,
    ghBranchList,
    branchOptions,
    setAuth,
    providers,
    setProvider,
    authOptions,
    urlPlaceholder,
    tokenHint,
    imageTriggerOptions,
    triggerOptions,
    setTrigger,
    builders,
    isStatic,
    isCompose,
    originOptions,
    originLocked,
    setOrigin,
    setPrebuilt,
    builderLocked,
    bresOptions,
    cpuOptions,
    memOptions,
    strategies,
    networkOptions,
    domainCerts,
    previewCerts,
    domainOk,
    previewExample,
    newHostKey,
    trustHostKey,
    runCheck,
    runDetect,
    statusToken,
    sourceReady,
    addVolume,
    volumeError,
    err,
    fieldError,
    pathsError,
  };
}

export type AppFormState = ReturnType<typeof useAppForm>;
const AppFormContext = createContext<AppFormState | null>(null);
export const AppFormProvider = AppFormContext.Provider;
export function useAppFormState(): AppFormState {
  const v = use(AppFormContext);
  if (!v) throw new Error("useAppFormState outside AppFormProvider");
  return v;
}

export type AppSection =
  | "overview"
  | "releases"
  | "log"
  | "previews"
  | "source"
  | "triggers"
  | "build"
  | "run"
  | "domain"
  | "variables"
  | "backups";

export function draftView(f: AppForm, env: EnvRow[]) {
  return {
    spec: buildSpec(f),
    env: envInput(env),
    token: f.token,
    key_id: f.keyId,
    host_key: f.hostKey,
    preview_password: f.previewPassword ? f.previewSecret : null,
  };
}

const sectionPaths: [RegExp, AppSection][] = [
  [/^spec\.source\.(trigger|branch)\b/, "triggers"],
  [/^(name|token|key_id|host_key|spec\.source)\b/, "source"],
  [/^spec\.run\.(domain|tls|certificate|spa)\b/, "domain"],
  [/^spec\.run\.(host_access|external_volumes|external_networks)\b/, "build"],
  [/^spec\.run\b/, "run"],
  [/^(spec\.preview|preview_password)\b/, "previews"],
  [/^spec\.build\b/, "build"],
  [/^env\b/, "variables"],
];

export function sectionOf(path: string, prebuilt: boolean): AppSection | undefined {
  if (prebuilt && /^spec\.build\.image\b/.test(path)) return "source";
  return sectionPaths.find(([re]) => re.test(path))?.[1];
}
