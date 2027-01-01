import { getBuiltinModels, getBuiltinProviders } from '@earendil-works/pi-ai/providers/all';
import { build } from 'esbuild';
import { rename, rm, writeFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';

const asset = name => fileURLToPath(new URL(`../../internal/saaspi/assets/${name}`, import.meta.url));
const output = asset('worker.cjs.gz');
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
async function publish(path, contents) {
  const bytes = gzipSync(contents, { level: 9 });
  const tmp = `${path}.${process.pid}`;
  try {
    await writeFile(tmp, bytes, { flag: 'wx' });
    await rename(tmp, path);
  } finally {
    await rm(tmp, { force: true });
  }
  return bytes.length;
}
console.log(`Pi worker: ${output} (${await publish(output, outputFiles[0].contents)} bytes)`);

// What the component knows about models by name: whether they read images and
// how much they hold. A gateway's vendor prefix is not part of the name. Where
// vendors disagree about images the answer stays unknown.
const models = new Map();
for (const provider of getBuiltinProviders()) {
  for (const { id, input, contextWindow } of getBuiltinModels(provider)) {
    const name = id.slice(id.lastIndexOf('/') + 1).toLowerCase();
    const known = models.get(name) ?? { image: new Set(), context: Infinity };
    known.image.add(input.includes('image'));
    if (contextWindow > 0) known.context = Math.min(known.context, contextWindow);
    models.set(name, known);
  }
}
const table = Object.fromEntries([...models].sort(([a], [b]) => a < b ? -1 : 1).map(([name, { image, context }]) =>
  [name, { image: image.size === 1 ? [...image][0] : undefined, context: Number.isFinite(context) ? context : undefined }]));
console.log(`Pi models: ${models.size} (${await publish(asset('models.json.gz'), JSON.stringify(table))} bytes)`);
