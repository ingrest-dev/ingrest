import { Archive, File, FileCode, FileCog, FileKey, Folder, FolderLock, Link } from "lucide-react";
import * as fc from "fast-check";
import { beforeEach, expect, test, vi } from "vite-plus/test";
import { i18n } from "@/i18n";
import {
  baseName,
  fileIcon,
  formatSize,
  isArchive,
  isDirLike,
  joinPath,
  languageFor,
  modeBits,
  parentPath,
  permFrom,
} from "./files";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

beforeEach(() => {
  void i18n.changeLanguage("en");
});

const entry = (name: string, type = "file", tag?: string) =>
  ({ name, type, tag }) as Parameters<typeof fileIcon>[0];
const segment = fc.stringMatching(/^[A-Za-z0-9._ -]{1,8}$/);
const path = fc.array(segment, { maxLength: 4 }).map((p) => `/${p.join("/")}`);

test("isArchive knows the double extensions", () => {
  for (const n of ["a.zip", "a.tar", "a.tar.gz", "a.tgz", "A.TAR.ZST", "a.tzst"])
    expect(isArchive(n)).toBe(true);
  for (const n of ["a.gz", "zip", "a.zip.txt"]) expect(isArchive(n)).toBe(false);
});

test("isDirLike follows directory symlinks only", () => {
  expect(isDirLike({ type: "dir" } as never)).toBe(true);
  expect(isDirLike({ type: "symlink", link_dir: true } as never)).toBe(true);
  expect(isDirLike({ type: "symlink" } as never)).toBe(false);
  expect(isDirLike({ type: "file" } as never)).toBe(false);
});

test("fileIcon checks kind before extension", () => {
  expect(fileIcon(entry("x.zip", "dir"))).toBe(Folder);
  expect(fileIcon(entry("x", "dir", "protected"))).toBe(FolderLock);
  expect(fileIcon(entry("x.zip", "symlink"))).toBe(Link);
  expect(fileIcon(entry(".env.local"))).toBe(FileKey);
  expect(fileIcon(entry("a.tar.gz"))).toBe(Archive);
  expect(fileIcon(entry("Dockerfile"))).toBe(FileCog);
  expect(fileIcon(entry("a.yaml"))).toBe(FileCog);
  expect(fileIcon(entry("a.go"))).toBe(FileCode);
  expect(fileIcon(entry("noext"))).toBe(File);
});

test("languageFor maps names to editor modes", () => {
  const lang = (n: string) => languageFor(n).lang;
  expect(lang("a.yml")).toBe("yaml");
  expect(lang(".env")).toBe("ini");
  expect(languageFor(".env.prod").label).toBe("dotenv");
  expect(lang("site.conf")).toBe("nginx");
  expect(lang("run.sh")).toBe("shell");
  expect(lang(".bashrc")).toBe("shell");
  expect(lang("Dockerfile.dev")).toBe("dockerfile");
  expect(lang("a.service")).toBe("ini");
  expect(lang("access.log.1")).toBe("log");
  expect(lang("syslog.2")).toBe("log");
});

test("languageFor falls back to plain text", () => {
  expect(languageFor("notes")).toEqual({ lang: "text", label: "Text" });
});

test("path helpers handle the root", () => {
  expect(joinPath("/", "a")).toBe("/a");
  expect(joinPath("/a", "b")).toBe("/a/b");
  expect(parentPath("/")).toBe("/");
  expect(parentPath("/a")).toBe("/");
  expect(parentPath("/a/b")).toBe("/a");
  expect(baseName("/")).toBe("/");
  expect(baseName("/a/b.txt")).toBe("b.txt");
});

test("joinPath inverts through parentPath and baseName", async () => {
  await fc.assert(
    fc.property(path, segment, (dir, name) => {
      const full = joinPath(dir, name);
      expect(parentPath(full)).toBe(dir);
      expect(baseName(full)).toBe(name);
    }),
  );
});

test("formatSize rounds by magnitude and stops at terabytes", () => {
  expect(formatSize(0)).toBe("0 B");
  expect(formatSize(1023)).toBe("1023 B");
  expect(formatSize(1024)).toBe("1.0 KB");
  expect(formatSize(1536)).toBe("1.5 KB");
  expect(formatSize(150 * 1024)).toBe("150 KB");
  expect(formatSize(5 * 1024 ** 3)).toBe("5.0 GB");
  expect(formatSize(2048 * 1024 ** 4)).toBe("2048 TB");
});

test("modeBits splits octal digits", () => {
  expect(modeBits("0755")).toEqual({ special: 0, owner: 7, group: 5, other: 5 });
  expect(modeBits("4750")).toEqual({ special: 4, owner: 7, group: 5, other: 0 });
  expect(modeBits("bad")).toEqual({ special: 0, owner: 0, group: 0, other: 0 });
});

test("permissions survive modeBits and permFrom", async () => {
  const d = fc.integer({ min: 0, max: 7 });
  await fc.assert(
    fc.property(fc.tuple(d, d, d, d), ([s, o, g, a]) => {
      const perm = `${s}${o}${g}${a}`;
      expect(permFrom(modeBits(perm))).toBe(perm);
    }),
  );
});
