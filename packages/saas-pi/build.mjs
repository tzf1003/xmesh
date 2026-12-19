import { build } from 'esbuild';
import { rename, rm, writeFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';

const output = fileURLToPath(new URL('../../internal/saaspi/assets/worker.cjs.gz', import.meta.url));
const { outputFiles } = await build({
  entryPoints: [fileURLToPath(new URL('worker.mjs', import.meta.url))],
  bundle: true,
  platform: 'node',
  format: 'cjs',
  target: 'node22.19',
  minify: true,
  legalComments: 'eof',
  write: false,
});
const bytes = gzipSync(outputFiles[0].contents, { level: 9 });
const tmp = `${output}.${process.pid}`;
try {
  await writeFile(tmp, bytes, { flag: 'wx' });
  await rename(tmp, output);
} finally {
  await rm(tmp, { force: true });
}
console.log(`Pi worker: ${output} (${bytes.length} bytes)`);
