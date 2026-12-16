import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import zlib from "node:zlib";

const root = process.argv[2];
const text = /\.(html|css|js|mjs|json|xml|svg|txt|webmanifest)$/;
const minLength = 256;
const lines = [];

const walk = (dir) => {
  for (const name of readdirSync(dir).sort()) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      walk(path);
      continue;
    }
    const data = readFileSync(path);
    const copies = text.test(name) && data.length >= minLength;
    if (copies) {
      writeFileSync(`${path}.gz`, zlib.gzipSync(data, { level: 9 }));
      writeFileSync(
        `${path}.br`,
        zlib.brotliCompressSync(data, {
          params: {
            [zlib.constants.BROTLI_PARAM_QUALITY]: 11,
            [zlib.constants.BROTLI_PARAM_SIZE_HINT]: data.length,
          },
        }),
      );
      writeFileSync(
        `${path}.zst`,
        zlib.zstdCompressSync(data, { params: { [zlib.constants.ZSTD_c_compressionLevel]: 19 } }),
      );
    }
    lines.push(`/${relative(root, path)}\t${copies ? 1 : 0}\t${data.length}`);
  }
};

walk(root);
writeFileSync(join(root, "paths.txt"), `${lines.join("\n")}\n`);
