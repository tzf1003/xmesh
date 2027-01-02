// Refresh the embedded PDF reader. The console reads PDFs in the browser, so the
// device needs no parser for untrusted files. Run with
// node internal/hostportal/vendor-pdf.mjs after changing the version.
import { execFileSync } from 'node:child_process';
import { mkdtemp, mkdir, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { gzipSync } from 'node:zlib';

const version = '6.5.438';
const target = new URL('static/pdf/', import.meta.url);
const work = await mkdtemp(join(tmpdir(), 'pdfjs-'));
try {
  execFileSync('npm', ['pack', `pdfjs-dist@${version}`, '--silent'], { cwd: work });
  execFileSync('tar', ['xzf', `pdfjs-dist-${version}.tgz`], { cwd: work });
  const read = name => readFile(join(work, 'package', name));
  await rm(target, { recursive: true, force: true });
  await mkdir(target, { recursive: true });
  const write = (name, data) => writeFile(new URL(name + '.gz', target), gzipSync(data, { level: 9 }));

  // The legacy build also runs on the older phone browsers.
  await write('pdf.mjs', await read('legacy/build/pdf.min.mjs'));
  await write('pdf.worker.mjs', await read('legacy/build/pdf.worker.min.mjs'));
  // The page's policy refuses WebAssembly, so only the script decoders of
  // scanned pages are shipped.
  for (const name of ['jbig2_nowasm_fallback.js', 'openjpeg_nowasm_fallback.js']) {
    await write(name, await read('wasm/' + name));
  }
  // One file instead of the 169 character maps: a length, a JSON index of
  // [offset, length] by name, then the maps.
  const index = {}, maps = [];
  let offset = 0;
  for (const name of (await readdir(join(work, 'package/cmaps'))).filter(name => name.endsWith('.bcmap')).sort()) {
    const data = await read('cmaps/' + name);
    index[name] = [offset, data.length];
    offset += data.length;
    maps.push(data);
  }
  const header = Buffer.from(JSON.stringify(index));
  const length = Buffer.alloc(4);
  length.writeUInt32LE(header.length);
  await write('cmaps.bin', Buffer.concat([length, header, ...maps]));

  const licenses = ['LICENSE', 'cmaps/LICENSE', 'wasm/LICENSE_JBIG2', 'wasm/LICENSE_PDFJS_JBIG2',
    'wasm/LICENSE_OPENJPEG', 'wasm/LICENSE_PDFJS_OPENJPEG'];
  const text = await Promise.all(licenses.map(async name => `==== ${name} ====\n\n${await read(name)}`));
  await writeFile(new URL('LICENSES.txt', target), `pdfjs-dist ${version} • vendor-pdf.mjs\n\n${text.join('\n')}`);
} finally {
  await rm(work, { recursive: true, force: true });
}
