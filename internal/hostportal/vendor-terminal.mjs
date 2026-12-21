// Refresh the embedded terminal from the existing, lockfile-pinned UI install.
// Run with node internal/hostportal/vendor-terminal.mjs after updating ui/.
import { readFile, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { dirname, resolve } from 'node:path';

const require = createRequire(new URL('../../ui/package.json', import.meta.url));
const { devDependencies } = require('./package.json');
for (const [module, files] of [
  ['@xterm/xterm', { 'lib/xterm.mjs': 'xterm.js', 'css/xterm.css': 'xterm.css' }],
  ['@xterm/addon-fit', { 'lib/addon-fit.mjs': 'fit.js' }],
]) {
  const dir = resolve(dirname(require.resolve(module)), '..');
  const read = name => readFile(resolve(dir, name), 'utf8');
  const { version } = JSON.parse(await read('package.json'));
  if (version !== devDependencies[module]) throw new Error('Install the UI lockfile before refreshing ' + module);
  const license = await read('LICENSE');
  for (const [path, target] of Object.entries(files)) {
    const source = (await read(path)).replace(/^\/\/# sourceMappingURL=.*$/m, '').trimEnd();
    const banner = '/*! ' + module + ' ' + version + ' • vendor-terminal.mjs\n' + license.trim() + '\n*/\n';
    await writeFile(new URL('static/' + target, import.meta.url), banner + source + '\n');
  }
}
