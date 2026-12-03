import {
  Archive,
  File,
  FileCode,
  FileCog,
  FileImage,
  FileKey,
  FileText,
  Folder,
  FolderLock,
  HardDrive,
  Layers,
  Link,
  Package,
  Rocket,
  ScrollText,
  Settings,
  Globe,
  type LucideIcon,
} from "lucide-react";
import type { FileEntry, FilePlace } from "@/api/gen";
import type { EditorLanguage } from "@/components/editor";
import { t } from "@/i18n";

export type Zone = FilePlace["zone"];

export const placeIcons: Partial<Record<string, LucideIcon>> = {
  sites: Globe,
  stacks: Layers,
  apps: Rocket,
  edge: FileCog,
  weblogs: ScrollText,
  logs: ScrollText,
  volumes: Package,
  data: Settings,
  root: HardDrive,
};

const codeExt =
  /\.(html?|vue|jsx?|tsx?|mjs|cjs|css|scss|php|py|go|rb|rs|java|sh|bash|zsh|sql|lua)$/i;
const configExt = /\.(conf|ya?ml|toml|ini|cfg|json|service|socket|timer|cnf)$/i;
const imageExt = /\.(png|jpe?g|gif|webp|svg|ico|avif|bmp)$/i;
const logExt = /(\.log(\.\d+)?|\.txt|\.md|syslog|messages)$/i;
const archiveExt = /\.(zip|tar|tar\.gz|tgz|tar\.zst|tzst)$/i;

export function isArchive(name: string) {
  return archiveExt.test(name);
}

export function isDirLike(e: FileEntry) {
  return e.type === "dir" || (e.type === "symlink" && !!e.link_dir);
}

export function fileIcon(
  e: Pick<FileEntry, "name" | "type" | "tag"> & { link_dir?: boolean },
): LucideIcon {
  if (e.type === "dir") return e.tag === "protected" ? FolderLock : Folder;
  if (e.type === "symlink") return Link;
  const n = e.name;
  if (/^\.env(\..+)?$/.test(n)) return FileKey;
  if (isArchive(n)) return Archive;
  if (imageExt.test(n)) return FileImage;
  if (configExt.test(n) || /^(Dockerfile|Caddyfile|Makefile)$/.test(n)) return FileCog;
  if (codeExt.test(n)) return FileCode;
  if (logExt.test(n)) return FileText;
  return File;
}

const languages: [RegExp, EditorLanguage, string][] = [
  [/\.ya?ml$/i, "yaml", "YAML"],
  [/^\.env(\..+)?$|\.env$/i, "ini", "dotenv"],
  [/\.conf$|nginx/i, "nginx", "Nginx"],
  [/\.(sh|bash|zsh)$|^\.(bashrc|profile|zshrc|bash_profile)$/i, "shell", "Shell"],
  [/\.json$/i, "json", "JSON"],
  [/\.(m?js|cjs|jsx)$/i, "javascript", "JavaScript"],
  [/\.(ts|tsx|mts)$/i, "typescript", "TypeScript"],
  [/\.(css|scss)$/i, "css", "CSS"],
  [/\.(html?|vue|xml|svg)$/i, "html", "HTML"],
  [/\.toml$/i, "toml", "TOML"],
  [/^(Dockerfile|Containerfile)(\..+)?$/, "dockerfile", "Dockerfile"],
  [/\.py$/i, "python", "Python"],
  [/\.(ini|cfg|cnf|service|socket|timer|properties)$/i, "ini", "INI"],
  [/\.sql$/i, "sql", "SQL"],
  [/\.go$/i, "go", "Go"],
  [/\.log(\.\d+)?$|^(syslog|messages|dmesg)(\.\d+)?$/i, "log", "Log"],
];

export function languageFor(name: string) {
  for (const [re, lang, label] of languages) if (re.test(name)) return { lang, label };
  return { lang: "text" as EditorLanguage, label: t("files.editor.plain") };
}

export function joinPath(dir: string, name: string) {
  return dir === "/" ? `/${name}` : `${dir}/${name}`;
}

export function parentPath(p: string) {
  const i = p.lastIndexOf("/");
  return i <= 0 ? "/" : p.slice(0, i);
}

export function baseName(p: string) {
  return p.slice(p.lastIndexOf("/") + 1) || "/";
}

export function formatSize(n: number): string {
  if (n < 1024) return t("files.units.b", { n: n });
  const units = ["kb", "mb", "gb", "tb"] as const;
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return t(`files.units.${units[i]}`, { n: v >= 100 ? Math.round(v) : v.toFixed(1) });
}

export function modeBits(perm: string) {
  const n = parseInt(perm, 8) || 0;
  return { special: (n >> 9) & 7, owner: (n >> 6) & 7, group: (n >> 3) & 7, other: n & 7 };
}

export function permFrom(bits: { special: number; owner: number; group: number; other: number }) {
  return `${bits.special ? bits.special : "0"}${bits.owner}${bits.group}${bits.other}`;
}
