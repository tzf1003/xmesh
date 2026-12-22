"""Offline release, installer and portal tests, with disposable signing keys."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

import release

VERSION = 'v0.1.0-saas.1'
WINDOWS = sys.platform == 'win32'


def run(*argv, env=None, success=True):
    proc = subprocess.run(argv, capture_output=True, env=env, timeout=300)
    if (proc.returncode == 0) != success:
        raise AssertionError(f'{Path(argv[0]).name}: unexpected exit {proc.returncode}\n{proc.stderr.decode(errors="replace")}')
    return proc.stdout.decode(errors='replace')


def keypair(path):
    run('ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-f', path)
    return path.with_suffix('.pub')


class ReleaseChecks(unittest.TestCase):
    def test_dependencies(self):
        release.check_deps(release.CONNECTOR | {'github.com/tailscale/go-winio'}, release.CONNECTOR)
        for path in ['tailscale.com/net/tsaddr', 'github.com/tailscale/wireguard-go/device',
                     'golang.zx2c4.com/wireguard/windows', 'golang.zx2c4.com/wintun', 'gvisor.dev/gvisor/pkg/tcpip',
                     'github.com/tzf1003/xmesh/internal/mesh']:
            with self.assertRaises(ValueError):
                release.check_deps([path], set())
        for path in release.CONNECTOR:
            with self.assertRaises(ValueError):
                release.check_deps(release.CONNECTOR - {path}, release.CONNECTOR)

    def test_release_identity(self):
        release.validate(VERSION, release.GITHUB)
        for v in ['v0.1.0', 'saas-' + VERSION, VERSION + '/..', 'v0.1.0-saas.01']:
            with self.assertRaises(ValueError):
                release.validate(v, release.GITHUB)
        for url in ['http://example.org', 'https://example.org:65536', 'https://bad..label', 'https://a/b/..', 'https://example.org/?q=abc', "https://a/'id'"]:
            with self.assertRaises(ValueError):
                release.validate(VERSION, url)

    def test_export(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            dist, out = work / 'dist', work / 'saas'
            dist.mkdir()
            pub = keypair(work / 'key')
            other = keypair(work / 'other')
            doc = dict(schema_version=1, product='xmesh-saas', channel='saas', version=VERSION, tag='saas-' + VERSION,
                       clients={}, servers={}, installers={})
            for target in release.TARGETS:
                file = dist / release.client(VERSION, target)
                file.write_bytes(target.encode())
                doc['clients'][target] = release.record(file)
            for name in release.INSTALLERS:
                file = dist / name
                file.write_bytes(name.encode())
                doc['installers'][name] = release.record(file)
            manifest = dist / release.MANIFEST
            manifest.write_bytes(json.dumps(doc).encode())
            run('ssh-keygen', '-Y', 'sign', '-n', release.NAMESPACE, '-f', work / 'key', manifest)
            command = [sys.executable, '-B', release.HERE / 'release.py', 'export-portal', '--version', VERSION,
                       '--input', dist, '--out', out, '--public-key']
            run(*command, other, success=False)
            run(*command, shutil.copy(pub, dist), success=False)
            file.write_bytes(b'tampered')
            run(*command, pub, success=False)
            self.assertFalse(out.exists())
            file.write_bytes(file.name.encode())
            run(*command, pub)
            run(*command, pub, success=False)
            index = json.loads((out / 'manifest.json').read_bytes())
            self.assertEqual(set(out.iterdir()), {out / VERSION, out / 'manifest.json'})
            self.assertEqual(index, dict(version=VERSION, sha256={k: v['sha256'] for k, v in doc['clients'].items()}))
            for target, digest in index['sha256'].items():
                name = 'xmesh-saas-' + target + ('.exe' if target.startswith('windows-') else '')
                self.assertEqual(hashlib.sha256((out / VERSION / name).read_bytes()).hexdigest(), digest)


class NativeInstall(unittest.TestCase):
    def test_signed_install_and_update(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            home, raw = root / 'user home', root / 'build'
            home.mkdir()
            env = dict(os.environ, HOME=str(home), USERPROFILE=str(home), XDG_CONFIG_HOME=str(home / '.config'),
                       APPDATA=str(home / 'AppData'), LOCALAPPDATA=str(home / 'Local'))
            cli = (home / 'Local/Programs/xmesh-saas/xmesh-saas.exe' if WINDOWS else home / '.local/bin/xmesh-saas')
            cli.parent.mkdir(parents=True)
            classic = cli.with_name('xmesh.exe' if WINDOWS else 'xmesh')
            classic.write_bytes(b'classic')
            target = '-'.join(run('go', 'env', 'GOOS', 'GOARCH').split())
            pub = keypair(root / 'key')
            tool = [sys.executable, '-B', release.HERE / 'release.py']
            for v in ('v0.1.0-saas.0', VERSION):
                dist = root / v
                flags = ['--version', v, '--public-key', pub]
                run(*tool, 'build', *flags, '--target', target, '--out', raw)
                run(*tool, 'package', *flags, '--partial', '--input', raw, '--sign-key', root / 'key', '--out', dist)
                run(*tool, 'verify', *flags, '--input', dist)
                if v == VERSION:
                    run(*tool, 'package', *flags, '--partial', '--input', raw, '--sign-key',
                        keypair(root / 'unexpected').with_suffix(''), '--out', root / 'bad', success=False)
                    self.assertFalse((root / 'bad').exists())
                client = dist / release.client(v, target)
                if target.startswith('linux-'):
                    name = release.server(v, target)
                    with tarfile.open(dist / (name + '.tar.gz')) as archive:
                        self.assertEqual(archive.getnames(), [name + '/xmesh-server'])
                        self.assertEqual(archive.getmembers()[0].mode, 0o755)
                    image = root / ('image-' + v)
                    run(*tool, 'server-context', *flags, '--input', dist, '--out', image)
                    self.assertEqual(run(image / name, 'version').strip(), 'xmesh-server ' + v)
                if WINDOWS:
                    pins = (dist / 'install-saas.ps1').read_text(encoding='utf-8')
                    self.assertIn(release.record(client)['sha256'], pins)
                    self.assertNotIn('@@WINDOWS_', pins)
                    install = ['powershell.exe', '-NoProfile', '-NonInteractive', '-File', dist / 'install-saas.ps1',
                               '-Offline', dist, '-Version', v, '-NoLaunch']
                else:
                    install = ['bash', dist / 'install-saas.sh', '--offline', dist, '--version', v, '--no-launch']
                    self.assertIn('--version ' + v + ']', run('bash', dist / 'install-saas.sh', '--help'))
                if v != VERSION:
                    signature = dist / 'saas-manifest.json.sig'
                    original = signature.read_bytes()
                    signature.write_bytes(b'invalid signature')
                    run(*install, env=env, success=False)
                    self.assertFalse(cli.exists())
                    signature.write_bytes(original)
                    previous = install
                    run(*install, env=env)
                    self.assertEqual(run(cli, 'version', env=env).strip(), 'xmesh-saas ' + v)
                    continue
                run(cli, 'update', '--offline', dist, '--check', env=env)
                with client.open('ab') as stream:
                    stream.write(b'!')
                run(cli, 'update', '--offline', dist, env=env, success=False)
                run(*install, env=env, success=False)
                self.assertIn('v0.1.0-saas.0', run(cli, 'version', env=env))
                shutil.copyfile(raw / client.name, client)
                run(cli, 'update', '--offline', dist, env=env)
                run(*previous, env=env, success=False)
                run(*install, env=env)
                self.assertEqual(run(cli, 'version', env=env).strip(), 'xmesh-saas ' + v)
                self.assertEqual(release.record(cli)['sha256'], release.record(client)['sha256'])
                self.assertEqual(classic.read_bytes(), b'classic')
                cmd = [*tool, 'commands', *flags, '--input', dist, '--migrate', '--server']
                sh, ps = run(*cmd, 'https://mesh.example.com').splitlines()
                for line, script, option in [(sh, 'install-saas.sh', '--migrate'), (ps, 'install-saas.ps1', '-Migrate')]:
                    self.assertIn('/saas-' + VERSION + '/' + script, line)
                    self.assertIn(release.record(dist / script)['sha256'], line)
                    self.assertIn(option, line)
                run(*cmd, "https://example.org/'", success=False)
                sh, ps = run(*tool, 'commands', *flags, '--input', dist, '--background', '--server', 'https://mesh.example.com').splitlines()
                self.assertIn(' --background', sh)
                self.assertIn(' -Background', ps)
                run(*install, '-Background' if os.name == 'nt' else '--background', env=env, success=False)
                switch = [*tool, 'commands', *flags, '--input', dist, '--switch', '--server', 'https://mesh.example.com']
                sh, ps = run(*switch).splitlines()
                self.assertIn(' --switch', sh)
                self.assertIn(' -SwitchNode', ps)
                for invalid in ('--background', '--migrate'):
                    run(*switch, invalid, success=False)
                run(*install, '-SwitchNode' if WINDOWS else '--switch', env=env, success=False)
                # A switch preflight must protect existing profiles before
                # publishing a new client, including on a clean install path.
                origin = 'https://mesh.example.com'
                config = (Path(env['APPDATA']) if WINDOWS else
                          home / 'Library/Application Support' if sys.platform == 'darwin' else
                          Path(env['XDG_CONFIG_HOME']))
                run(cli, 'rollback', '--server', 'https://other.example.com', env=env, success=False)
                state = config / 'xmesh-saas' / hashlib.sha256(origin.encode()).hexdigest()[:32]
                state.mkdir(mode=0o700)
                receipt = state / 'consent.json'
                receipt.write_bytes(b'{}')
                options = (['-Server', origin, '-SwitchNode', '-Relay', '-ReadOnly'] if WINDOWS else
                           ['--server', origin, '--switch', '--relay', '--readonly'])
                result = run(*install[:-1], *options, env=env, success=False)
                self.assertNotIn(str(cli), result)
                self.assertFalse(state.with_suffix('.switch.lock').exists())
                self.assertFalse(state.with_suffix('.lock').exists())
                self.assertFalse(state.with_suffix('.switch.json').exists())
                self.assertEqual(receipt.read_bytes(), b'{}')
                self.assertEqual(classic.read_bytes(), b'classic')
                # The ordinary installation path must reach verified discovery,
                # including a fail-closed explicit source, before publication.
                fresh = root / 'clean'
                fresh.mkdir()
                clean_env = dict(env, HOME=str(fresh), USERPROFILE=str(fresh), APPDATA=str(fresh / 'AppData'),
                                 LOCALAPPDATA=str(fresh / 'Local'), XDG_CONFIG_HOME=str(fresh / '.config'))
                source = ['-Source' if WINDOWS else '--source', fresh / 'missing']
                normal = [*install[:-1], '-Server' if WINDOWS else '--server', origin, *source]
                result = subprocess.run(normal, env=clean_env, capture_output=True, timeout=60)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((fresh / cli.relative_to(home)).exists())
                if not WINDOWS:
                    self.assertIn('未找到经典版用户节点服务', result.stderr.decode(errors='replace'))
                portal = root / 'switch-portal'
                run(*tool, 'export-portal', *flags, '--input', dist, '--out', portal)
                index = json.loads((portal / 'manifest.json').read_bytes())
                self.assertIs(index['takeover'], True)
                self.assertIs(index['github_fallback'], True)
                self.assertTrue((portal / 'archive').is_dir())
                for name in release.INSTALLERS:
                    self.assertEqual(index['installers'][name], release.record(dist / name)['sha256'])
                    self.assertEqual((portal / v / name).read_bytes(), (dist / name).read_bytes())
                for name in (release.MANIFEST, release.MANIFEST + '.sig'):
                    self.assertEqual(index['verification'][name], release.record(dist / name)['sha256'])
                    self.assertEqual((portal / v / name).read_bytes(), (dist / name).read_bytes())
                if not WINDOWS:
                    self.check_switch_mirror(root, dist, portal, target, origin, options, env)
                run('go', 'test', '-count=1', './scripts/saas',
                    env=dict(os.environ, XMESH_SAAS_PORTAL_TEST_DIR=str(portal)))

    def check_switch_mirror(self, root, dist, portal, target, origin, options, env):
        # Use the actual installer with local copies of both public layouts.
        curl = root / 'curl'
        curl.write_text('''#!/bin/bash
set -eu
while [ "$#" -gt 3 ]; do shift; done
printf '%s\\n' "$1" >> "$TRACE"
case "$1" in
    "$PORTAL_URL"/*)
        if [ "$MODE" = fallback ]; then exit 22; fi
        if [ "$MODE" = corrupt ] && [[ "$1" = *.sig ]]; then echo invalid > "$3"; exit 0; fi
        cp "$PORTAL_FILES/${1##*/}" "$3" ;;
    "$RELEASE_URL"/*) cp "$DIST_FILES/${1##*/}" "$3" ;;
    *) exit 23 ;;
esac
''')
        curl.chmod(0o700)
        trace = root / 'trace'
        base = origin + '/saas/' + VERSION
        fallback = release.GITHUB + '/saas-' + VERSION
        for mode in ('portal', 'fallback', 'corrupt'):
            trace.write_text('')
            test_env = dict(env, PATH=str(root) + os.pathsep + env['PATH'], MODE=mode, TRACE=str(trace),
                            PORTAL_URL=base, PORTAL_FILES=str(portal / VERSION), RELEASE_URL=fallback, DIST_FILES=str(dist))
            # The protected profile makes preflight stop before installation.
            result = subprocess.run(['bash', dist / 'install-saas.sh', *options], env=test_env,
                                    capture_output=True, timeout=60)
            self.assertNotEqual(result.returncode, 0)
            expected = []
            for entry in (release.MANIFEST, release.MANIFEST + '.sig', 'xmesh-saas-' + target):
                expected.append(base + '/' + entry)
                if mode == 'fallback':
                    expected.append(fallback + '/' + (release.client(VERSION, target) if entry.startswith('xmesh-') else entry))
                if mode == 'corrupt' and entry.endswith('.sig'):
                    self.assertIn(b'publisher signature', result.stderr)
                    break
            self.assertEqual(trace.read_text().splitlines(), expected)
            self.assertNotIn(b'SHA-256 mismatch', result.stderr)


if __name__ == '__main__':
    unittest.main()
