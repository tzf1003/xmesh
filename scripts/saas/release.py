#!/usr/bin/env python3
"""Build, sign, verify and generate console commands for one SaaS release."""
import argparse
import base64
import gzip
import hashlib
import json
import mmap
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
GITHUB = 'https://github.com/tzf1003/xmesh/releases/download'
PACKAGE = 'github.com/tzf1003/xmesh/internal/saasupdate'
TARGETS = [f'{system}-{arch}' for system in ('darwin', 'linux', 'windows') for arch in ('amd64', 'arm64')]
VERSION = re.compile(r'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-saas\.(0|[1-9][0-9]*)')
ORIGIN = r'https://(?:[a-zA-Z0-9.-]+|\[[a-fA-F0-9:]+\])(?::[1-9][0-9]{0,4})?'
MANIFEST = 'saas-manifest.json'
NAMESPACE = 'xmesh-saas-update'
INSTALLERS = ('install-saas.sh', 'install-saas.ps1')
CONNECTOR = {'github.com/quic-go/quic-go', 'github.com/zalando/go-keyring'}
REQUIRED = CONNECTOR | {'github.com/tzf1003/xmesh/' + package for package in (
    'cmd/xmesh-saas', 'cmd/xmesh-server', 'internal/saaspi', 'internal/saaslogin', 'internal/saasdaemon',
    'internal/saaslink', 'internal/saasquic', 'internal/saaspoll', 'internal/saasupdate')}
RUNTIMES = re.compile(r'^(?:tailscale\.com|gvisor\.dev/gvisor|github\.com/tzf1003/xmesh/internal/mesh)(?:/|$)|(?:^|/)(?:wireguard|wintun)(?:[-/]|$)', re.I)


def check_deps(paths, required):
    packages = set(paths)
    blocked = sorted(p for p in packages if RUNTIMES.search(p))
    if blocked:
        raise ValueError('runtime network dependencies: ' + ', '.join(blocked))
    missing = required - packages
    if missing:
        raise ValueError('missing SaaS dependencies: ' + ', '.join(sorted(missing)))


def trusted_key(path):
    raw = path.read_text().strip()
    if len(raw.splitlines()) != 1:
        raise ValueError('expected one trusted publisher key')
    fields = raw.split()
    if len(fields) < 2 or fields[0] != 'ssh-ed25519':
        raise ValueError('expected a trusted OpenSSH Ed25519 public key')
    blob = base64.b64decode(fields[1], validate=True)
    if len(blob) != 51 or not blob.startswith(b'\0\0\0\x0bssh-ed25519\0\0\0\x20'):
        raise ValueError('invalid Ed25519 public key')
    return fields[1]


def validate_origin(value):
    if len(value) > 300 or not re.fullmatch(ORIGIN, value):
        raise ValueError('expected an HTTPS server origin')
    parsed = urlsplit(value)
    host = parsed.hostname
    if parsed.port == 0 or len(host) > 253 or any(
            not label or len(label) > 63 or label.startswith('-') or label.endswith('-') for label in host.split('.')):
        raise ValueError('invalid HTTPS server hostname or port')


def validate(version, root):
    if not VERSION.fullmatch(version) or len(version) > 80:
        raise ValueError('expected vMAJOR.MINOR.PATCH-saas.N')
    if not re.fullmatch(ORIGIN + r'(?:/[a-zA-Z0-9._~-]+)*', root) or any(x in ('.', '..') for x in root.split('/')):
        raise ValueError('expected an HTTPS distribution root')
    validate_origin('https://' + urlsplit(root).netloc)


def client(version, target):
    return f'xmesh-saas-{version}-{target}' + ('.exe' if target.startswith('windows-') else '')


def server(version, target):
    return f'xmesh-server-{version}-{target}'


def build(args, key):
    worker = ROOT / 'internal/saaspi/assets/worker.cjs.gz'
    models = worker.with_name('models.json.gz')
    if not all(path.is_file() and gzip.decompress(path.read_bytes()) for path in (worker, models)):
        raise ValueError('build packages/saas-pi before compiling xmesh-saas')
    args.out.mkdir(parents=True, exist_ok=True)
    system, arch = args.target.split('-')
    env = dict(os.environ, CGO_ENABLED='0', GOOS=system, GOARCH=arch)

    def compile_go(cmd, flags, dest):
        subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags', '-s -w ' + flags,
                        '-o', args.out.resolve() / dest, './cmd/' + cmd], env=env, cwd=ROOT, check=True)

    flags = f'-X main.version={args.version} -X {PACKAGE}.publisherKey={key} -X {PACKAGE}.channelRoot={args.root}'
    name = client(args.version, args.target)
    compile_go('xmesh-saas', flags, name)
    inspect(args.out / name, args.target, 'xmesh-saas', (args.version, key, args.root), worker.read_bytes())
    if system == 'linux':
        name = server(args.version, args.target)
        compile_go('xmesh-server', f'-X main.buildVersion={args.version}', name)
        inspect(args.out / name, args.target, 'xmesh-server', (args.version,))


def inspect(path, target, program, required, worker=None):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f'missing build {path.name}')
    info = json.loads(subprocess.check_output(['go', 'version', '-m', '-json', path]))
    check_deps((m['Path'] for m in info['Deps']), CONNECTOR if program == 'xmesh-saas' else set())
    settings = {entry['Key']: entry.get('Value') for entry in info['Settings']}
    if (info['Path'] != 'github.com/tzf1003/xmesh/cmd/' + program or
            settings['GOOS'] + '-' + settings['GOARCH'] != target):
        raise ValueError(f'build target mismatch for {path.name}')
    with path.open('rb') as stream, mmap.mmap(stream.fileno(), 0, access=mmap.ACCESS_READ) as data:
        if worker is not None and data.find(worker) < 0:
            raise ValueError(f'missing embedded Pi worker in {path.name}')
        if any(data.find(value.encode() + b'\0') < 0 for value in required):
            raise ValueError(f'check version and publisher build flags for {path.name}')


def record(path):
    size = path.stat().st_size
    if path.is_symlink() or not path.is_file() or not 0 < size <= 512 << 20:
        raise ValueError(f'invalid release file {path.name}')
    with path.open('rb') as stream:
        sha = hashlib.file_digest(stream, 'sha256').hexdigest()
    return dict(name=path.name, size=size, sha256=sha)


def unique_fields(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError('duplicate manifest field')
    return obj


def verify(directory, key, version, *, metadata=None):
    manifest = directory / MANIFEST
    for meta, limit in ((manifest, 65536), (directory / (MANIFEST + '.sig'), 4096)):
        if meta.is_symlink() or not meta.is_file() or not 0 < meta.stat().st_size <= limit:
            raise ValueError(f'invalid metadata {meta.name}')
    with tempfile.TemporaryDirectory() as work:
        allowed = Path(work) / 'allowed_signers'
        allowed.write_text(f'publisher ssh-ed25519 {key}\n', encoding='ascii')
        data = manifest.read_bytes()
        signature = Path(work) / 'manifest.sig'
        signature.write_bytes((directory / (MANIFEST + '.sig')).read_bytes())
        subprocess.run(['ssh-keygen', '-Y', 'verify', '-f', allowed, '-I', 'publisher', '-n', NAMESPACE,
                        '-s', signature], input=data, stdout=subprocess.DEVNULL, check=True)
        if metadata is not None:
            metadata.update({MANIFEST: data, MANIFEST + '.sig': signature.read_bytes()})
    doc = json.loads(data, object_pairs_hook=unique_fields)
    if (not isinstance(doc, dict) or set(doc) != {'schema_version', 'channel', 'product', 'version', 'tag', 'clients', 'servers', 'installers'} or
            type(doc['schema_version']) is not int or any(not isinstance(doc[k], dict) for k in ('clients', 'servers', 'installers'))):
        raise ValueError('unexpected manifest schema')
    if (doc['schema_version'], doc['channel'], doc['product'], doc['version'], doc['tag']) != (1, 'saas', 'xmesh-saas', version, 'saas-' + version):
        raise ValueError('release identity mismatch')
    if set(doc['installers']) != set(INSTALLERS) or not doc['clients']:
        raise ValueError('missing release assets')
    for kind in ('clients', 'servers', 'installers'):
        for name, entry in doc[kind].items():
            if kind == 'clients' and name in TARGETS:
                expected = client(version, name)
            elif kind == 'servers' and name in ('linux-amd64', 'linux-arm64'):
                expected = server(version, name) + '.tar.gz'
            elif kind == 'installers' and name in INSTALLERS:
                expected = name
            else:
                raise ValueError('unexpected platform or installer')
            if not isinstance(entry, dict) or type(entry.get('size')) is not int or record(directory / expected) != entry:
                raise ValueError('release file mismatch: ' + expected)
    return doc


def package(args, key):
    v, raw = args.version, args.input
    if args.out.exists() or args.out.is_symlink():
        raise ValueError('select a new release output directory')
    args.out.parent.mkdir(parents=True, exist_ok=True)
    doc = dict(schema_version=1, product='xmesh-saas', channel='saas', version=v, tag='saas-' + v,
               clients={}, servers={}, installers={})
    with tempfile.TemporaryDirectory(dir=args.out.parent) as work:
        dist = Path(work)
        for p in TARGETS:
            name = client(v, p)
            if args.partial and not (raw / name).exists():
                continue
            inspect(raw / name, p, 'xmesh-saas', (v, key, args.root))
            shutil.copyfile(raw / name, dist / name)
            doc['clients'][p] = record(dist / name)
            if p.startswith('linux-'):
                name = server(v, p)
                inspect(raw / name, p, 'xmesh-server', (v,))
                archive = dist / (name + '.tar.gz')
                with tarfile.open(archive, 'w:gz') as bundle:
                    file = bundle.gettarinfo(str(raw / name), arcname=name + '/xmesh-server')
                    file.mode, file.uid, file.gid, file.uname, file.gname = 0o755, 0, 0, '', ''
                    with (raw / name).open('rb') as stream:
                        bundle.addfile(file, stream)
                doc['servers'][p] = record(archive)
        if not doc['clients']:
            raise ValueError('missing clients')
        for name in INSTALLERS:
            template = (HERE / name).read_text(encoding='utf-8')
            script = template.replace('@@PUBLISHER@@', key).replace('@@VERSION@@', v).replace('@@ROOT@@', args.root)
            if name == 'install-saas.ps1':
                for arch in ('amd64', 'arm64'):
                    client_pin = doc['clients'].get('windows-' + arch, {}).get('sha256', '')
                    script = script.replace('@@WINDOWS_' + arch.upper() + '@@', client_pin)
            (dist / name).write_bytes(script.encode('utf-8'))
            doc['installers'][name] = record(dist / name)
        manifest = dist / MANIFEST
        manifest.write_bytes((json.dumps(doc, indent=2) + '\n').encode())
        subprocess.run(['ssh-keygen', '-Y', 'sign', '-f', args.sign_key, '-n', NAMESPACE, manifest], check=True)
        verify(dist, key, v)
        dist.rename(args.out)


def supports_switch(directory):
    return all(marker in (directory / name).read_bytes() for name, marker in
               zip(INSTALLERS, (b'--switch)', b'[switch]$SwitchNode'), strict=True))


def export_portal(args, key):
    """Publish one fully verified, read-only hostportal tree in a new directory."""
    metadata = {}
    doc = verify(args.input, key, args.version, metadata=metadata)
    if args.out.exists() or args.out.is_symlink():
        raise ValueError('select a new portal output directory')
    args.out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=args.out.parent) as work:
        stage = Path(work)
        clients = stage / args.version
        clients.mkdir()
        checksums = {}
        for target, entry in doc['clients'].items():
            dest = clients / ('xmesh-saas-' + target + ('.exe' if target.startswith('windows-') else ''))
            shutil.copyfile(args.input / entry['name'], dest)
            if record(dest) != dict(entry, name=dest.name):
                raise ValueError('copied portal client mismatch: ' + target)
            checksums[target] = entry['sha256']
        index = dict(version=args.version, sha256=checksums)
        if supports_switch(args.input):
            # Mounting a retained release directory inside a read-only export
            # needs an existing mount point.
            (stage / 'archive').mkdir()
            if os.name != 'nt':
                (stage / 'archive').chmod(0o755)
            if all(marker in (args.input / name).read_bytes() for name, marker in
                   zip(INSTALLERS, (b'args=(install --server', b"@('install', '--server'"), strict=True)):
                index['takeover'] = True
            if all(f"'{GITHUB}'" in (args.input / name).read_text(encoding='utf-8') for name in INSTALLERS):
                index['github_fallback'] = True
            index['verification'] = {}
            for name, data in metadata.items():
                dest = clients / name
                dest.write_bytes(data)
                digest = hashlib.sha256(data).hexdigest()
                if record(dest)['sha256'] != digest:
                    raise ValueError('copied signature metadata mismatch: ' + name)
                index['verification'][name] = digest
            index['installers'] = {}
            for name in INSTALLERS:
                dest = clients / name
                shutil.copyfile(args.input / name, dest)
                if record(dest) != doc['installers'][name]:
                    raise ValueError('copied portal installer mismatch: ' + name)
                index['installers'][name] = doc['installers'][name]['sha256']
        (stage / 'manifest.json').write_bytes((json.dumps(index, indent=2) + '\n').encode())
        # Published files are public data. A distinct unprivileged server UID
        # needs read access even when the operator builds under umask 077.
        if os.name != 'nt':
            for path in [stage / 'manifest.json', *clients.iterdir()]:
                path.chmod(0o444)
            clients.chmod(0o755)
            stage.chmod(0o755)
        stage.rename(args.out)
    print('Verified and exported', args.out / 'manifest.json')


def server_context(args, key):
    """Extract just the signed Linux binaries into a minimal Docker context."""
    doc = verify(args.input, key, args.version)
    if not doc['servers'] or args.out.exists() or args.out.is_symlink():
        raise ValueError('supply Linux releases and a new image context directory')
    args.out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=args.out.parent) as work:
        stage = Path(work)
        for target, entry in doc['servers'].items():
            name = server(args.version, target)
            archive = stage / entry['name']
            shutil.copyfile(args.input / entry['name'], archive)
            if record(archive) != entry:
                raise ValueError('copied server archive mismatch')
            with tarfile.open(archive, 'r:gz') as bundle:
                member = bundle.next()
                if (not member or member.name != name + '/xmesh-server' or not member.isfile() or
                        not 0 < member.size <= 512 << 20):
                    raise ValueError('expected a single server executable')
                with bundle.extractfile(member) as stream, (stage / name).open('xb') as dest:
                    shutil.copyfileobj(stream, dest)
                if bundle.next() is not None:
                    raise ValueError('unexpected archive contents')
            archive.unlink()
            (stage / name).chmod(0o755)
        shutil.copyfile(HERE / 'Dockerfile', stage / 'Dockerfile')
        stage.rename(args.out)
    print('Verified and prepared', args.out)


def commands(args, key):
    doc = verify(args.input, key, args.version)
    validate_origin(args.server)
    if args.switch and (args.background or not supports_switch(args.input)):
        raise ValueError('use --switch with a release that supports service switching, omitting --background')
    for installer in INSTALLERS:
        if f"'{args.root}'" not in (args.input / installer).read_text(encoding='utf-8'):
            raise ValueError('use the distribution root built into the signed installer')
    url = args.root + '/' + doc['tag']
    sh, ps = [doc['installers'][name]['sha256'] for name in INSTALLERS]
    print(f'''(f=$(mktemp) || exit 1; trap 'rm -f "$f"' EXIT; curl -qfsSL --proto '=https' --proto-redir '=https' '{url}/install-saas.sh' -o "$f" && test "$(openssl dgst -sha256 -r "$f" | cut -d' ' -f1)" = '{sh}' && bash "$f" --version '{args.version}' --server '{args.server}'{' --switch' if args.switch else ' --migrate' if args.migrate else ''}{' --background' if args.background else ''})''')
    print(f'''& {{ $ErrorActionPreference='Stop'; $f=Join-Path ([IO.Path]::GetTempPath()) "$([guid]::NewGuid()).ps1"; try {{ Invoke-WebRequest -UseBasicParsing '{url}/install-saas.ps1' -OutFile $f; if ((Get-FileHash -LiteralPath $f -Algorithm SHA256).Hash -ne '{ps}') {{ throw 'Installer SHA-256 mismatch' }}; & $f -Version '{args.version}' -Server '{args.server}'{' -SwitchNode' if args.switch else ' -Migrate' if args.migrate else ''}{' -Background' if args.background else ''} }} finally {{ Remove-Item -LiteralPath $f -Force -ErrorAction SilentlyContinue }} }}''')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='command', required=True)
    sub.add_parser('check-deps', help='check go list -deps output on stdin')
    descriptions = {
        'build': 'compile the Agent and matching Linux server for one target',
        'package': 'inspect raw binaries, render installers and sign a new release',
        'verify': 'verify the signed manifest and all release attachments',
        'export-portal': 'verify a release and export the hostportal /saas directory',
        'server-context': 'verify a release and prepare the Linux image build context',
        'commands': 'verify a release and print Bash and PowerShell installation commands',
    }
    for command, help_text in descriptions.items():
        p = sub.add_parser(command, help=help_text)
        p.add_argument('--public-key', required=True, type=Path, help='independently approved Ed25519 .pub file')
        p.add_argument('--version', required=True)
        if command in ('build', 'package', 'commands'):
            p.add_argument('--root', default=GITHUB, help='HTTPS directory containing saas-v... release directories')
        if command == 'build':
            p.add_argument('--target', choices=TARGETS, required=True)
        else:
            p.add_argument('--input', type=Path, required=True)
        if command in ('build', 'package', 'export-portal', 'server-context'):
            p.add_argument('--out', type=Path, required=True)
        if command == 'package':
            p.add_argument('--sign-key', required=True, type=Path)
            p.add_argument('--partial', action='store_true', help='allow a local subset of the release matrix')
        if command == 'commands':
            p.add_argument('--server', required=True)
            mode = p.add_mutually_exclusive_group()
            mode.add_argument('--migrate', action='store_true')
            mode.add_argument('--switch', action='store_true', help='switch an installed classic user service to SaaS')
            p.add_argument('--background', action='store_true')
    args = parser.parse_args()
    try:
        if args.command == 'check-deps':
            check_deps(sys.stdin.read().splitlines(), REQUIRED)
            return
        validate(args.version, getattr(args, 'root', GITHUB))
        if hasattr(args, 'input') and (args.public_key.absolute().is_relative_to(args.input.absolute()) or
                                       args.public_key.resolve().is_relative_to(args.input.resolve())):
            raise ValueError('keep the trusted publisher key outside the release directory')
        key = trusted_key(args.public_key)
        if args.command == 'verify':
            verify(args.input, key, args.version)
            print('Verified', args.version)
        else:
            actions = {'build': build, 'package': package, 'export-portal': export_portal,
                       'server-context': server_context, 'commands': commands}
            actions[args.command](args, key)
    except (ValueError, KeyError, OSError, tarfile.TarError, subprocess.CalledProcessError) as exc:
        parser.exit(1, f'SaaS release: {exc}\n')


if __name__ == '__main__':
    main()
