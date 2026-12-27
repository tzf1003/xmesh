#!/usr/bin/env python3
"""Exercise two real xmesh processes through an isolated HTTPS xmesh-server."""
import argparse
import base64
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import socket
import ssl
import subprocess
import tempfile
import time
from urllib.parse import parse_qs, urlencode, urlsplit


def port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def wait_for(predicate, label, timeout=16):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(.1)
    raise AssertionError('timeout: ' + label)


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise AssertionError('process did not drain')


class Client:
    surface = "full"

    def __init__(self, base, cert):
        self.base = base
        self.ctx = ssl.create_default_context(cafile=str(cert))
        self.cookies = {}
        self.session = None
        self.number = 0

    def request(self, path, data=None, *, form=False, bearer='', status=(200,), mcp=False):
        headers = {'Origin': self.base}
        if self.cookies and not mcp:
            headers['Cookie'] = '; '.join(f'{k}={v}' for k, v in self.cookies.items())
        if data is not None:
            headers['Content-Type'] = 'application/x-www-form-urlencoded' if form else 'application/json'
            data = urlencode(data) if form else json.dumps(data)
        if bearer:
            headers['Authorization'] = 'Bearer ' + bearer
        if mcp:
            headers['Accept'] = 'application/json, text/event-stream'
            headers['MCP-Protocol-Version'] = '2025-11-25'
            if self.session:
                headers['Mcp-Session-Id'] = self.session
        conn = http.client.HTTPSConnection(urlsplit(self.base).netloc, context=self.ctx, timeout=18)
        try:
            conn.request('POST' if data is not None else 'GET', path, data, headers)
            response = conn.getresponse()
            body = response.read().decode()
            if response.status not in status:
                raise AssertionError(f'{path.split("?")[0]} HTTP {response.status}, wanted {status}')
            for key, value in response.getheaders():
                if key.lower() == 'set-cookie':
                    name, val = value.split(';')[0].split('=', 1)
                    self.cookies[name] = val
            if mcp:
                self.session = response.getheader('Mcp-Session-Id') or self.session
            if response.status == 302:
                return parse_qs(urlsplit(response.getheader('Location')).query)
            if not body:
                return None
            media = response.getheader('Content-Type', '')
            if 'event-stream' in media:
                items = [json.loads(line[5:]) for line in body.splitlines() if line.startswith('data:') and line[5:].strip()]
                return next(x for x in items if x.get('id') == self.number)
            return json.loads(body) if 'json' in media else body
        finally:
            conn.close()

    def oauth(self):
        self.session = None
        self.path = urlsplit(self.overview()['mcp_url']).path
        prefix = self.path.removesuffix('/mcp')
        meta = self.request('/.well-known/oauth-protected-resource' + self.path)
        assert meta['resource'] == self.base + self.path
        issuer = self.request('/.well-known/oauth-authorization-server' + prefix)
        assert issuer['issuer'] == self.base + prefix
        callback = 'http://127.0.0.1:4242/callback'
        reg = self.request(prefix + '/oauth/register', {'client_name': 'xmesh acceptance', 'redirect_uris': [callback],
                           'token_endpoint_auth_method': 'none'}, status=(201,))
        verifier = secrets.token_urlsafe(48)
        challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).decode().rstrip('=')
        state = secrets.token_urlsafe(18)
        common = dict(client_id=reg['client_id'], redirect_uri=callback, resource=self.base + self.path)
        authorize = prefix + '/oauth/authorize?' + urlencode(dict(common, response_type='code', state=state,
                        code_challenge=challenge, code_challenge_method='S256'))
        page = self.request(authorize)
        csrf = re.search(r'name="csrf" value="([^"]+)"', page).group(1)
        redirect = self.request(authorize, dict(self.login, csrf=csrf, consent='yes'), form=True, status=(302,))
        assert redirect['state'] == [state] and redirect['iss'] == [issuer['issuer']]
        token = self.request(prefix + '/oauth/token', dict(common, grant_type='authorization_code',
                             code=redirect['code'][0], code_verifier=verifier), form=True)
        self.initialize(token['access_token'])

    def initialize(self, bearer):
        self.bearer = bearer
        self.rpc('initialize', dict(protocolVersion='2025-11-25', capabilities={}, clientInfo=dict(name='check', version='1')))
        self.rpc('notifications/initialized', {})
        assert self.session

    def rpc(self, method, params):
        self.number += 1
        body = dict(method=method, jsonrpc='2.0', params=params)
        if not method.startswith('notifications/'):
            body['id'] = self.number
        return self.request(self.path, body, mcp=True, bearer=self.bearer, status=(200, 202))

    def overview(self):
        return self.request('/v1/overview')

    def online(self):
        return [d['device_id'] for d in self.overview()['devices'] if d['online']]

    def dispatch(self, name, args):
        if self.surface == 'full':
            name = 'workstation__' + name
        elif self.surface == 'compact':
            args = {'device': 'workstation', 'tool': name, 'arguments': args}
            name = 'tools_call'
        else:
            args = dict(args, device='workstation')
        return self.rpc('tools/call', {'name': name, 'arguments': args})

    def call(self, name, args):
        reply = self.dispatch(name, args)
        assert 'result' in reply and not reply['result'].get('isError'), name
        return reply['result']['structuredContent']

    def read(self):
        return self.dispatch('fs_read', {'path': 'marker.txt'})

    def check_data(self):
        listed = self.rpc('tools/list', {})
        names = {x['name'] for x in listed['result']['tools']}
        if self.surface == 'full':
            # The default scopes offer exec, so only the node's own grant decides.
            assert 'workstation__fs_read' in names and ('workstation__exec_run' in names) == self.exec_granted, sorted(names)
        else:
            assert 'tools_search' in names and 'tools_call' in names
            assert ('fs_read' in names) == (self.surface == 'unified')
            found = self.rpc('tools/call', dict(name='tools_search', arguments={'pattern': 'fs_read'}))
            hits = found['result']['structuredContent']['tools']
            assert len(hits) == 1 and hits[0]['device'] == 'workstation' and hits[0]['tool'] == 'fs_read'
        rows = self.rpc('tools/call', dict(name='devices_list', arguments={}))['result']['structuredContent']['devices']
        assert len(rows) == 1 and rows[0]['device_id'] == self.device
        reply = self.read()['result']
        assert not reply.get('isError') and self.marker in reply['structuredContent']['content']
        self.trace = reply['_meta']['xmesh/trace_id']
        assert re.fullmatch('[0-9a-f]{32}', self.trace)
        return len(names)

    def extended(self, root):
        from file_transfer import upload, download
        source, copy = root / 'source', root / 'copy'
        source.write_bytes(secrets.token_bytes((2 << 20) + 97))
        upload(self, 'fs_upload', source, 'roundtrip.bin', False)
        download(self, 'fs_download', 'roundtrip.bin', copy, False)
        assert source.read_bytes() == copy.read_bytes()
        executed = self.call('exec_run', {'cmd': 'printf', 'args': ['hosted-ok']})
        assert executed['exit_code'] == 0 and executed['stdout'] == 'hosted-ok'
        sid = self.call('pty_open', {'cols': 80, 'rows': 24})['session_id']
        try:
            self.call('pty_write', {'session_id': sid, 'data': "printf 'hosted-%s' terminal\n"})
            text, cursor = '', 0
            deadline = time.monotonic() + 6
            while 'hosted-terminal' not in text and time.monotonic() < deadline:
                out = self.call('pty_read', {'session_id': sid, 'cursor': cursor, 'wait_ms': 100})
                text += out['data']
                cursor = out['next_cursor']
            assert 'hosted-terminal' in text
        finally:
            assert self.call('pty_close', {'session_id': sid})['state'] == 'closed'
        return dict(exec_stdout='hosted-ok', pty_roundtrip=True, bytes=copy.stat().st_size,
                    sha256=hashlib.sha256(copy.read_bytes()).hexdigest())


def accept(root, server, binary, emit):
    addr = '127.0.0.1:' + str(port())
    base = 'https://' + addr
    state = root / 'edge'
    processes = []
    env = {k: v for k, v in os.environ.items() if not k.startswith(('XMESH_', 'STRIPE_'))}
    env.update(HOME=str(root), XDG_CONFIG_HOME=str(root/'config'), NO_PROXY='localhost,127.0.0.1')

    def launch(*args):
        p = subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, cwd=root, env=env)
        processes.append(p)
        return p

    def start_edge(surface='full'):
        options = ['--surface', surface]
        if surface == 'compact':
            options += ['--scopes', 'devices:read sys:* fs:* exec:* pty:*']
        edge = launch(server, '--local', '--state-dir', state, '--listen', addr, *options)
        def healthy():
            if edge.poll() is not None:
                raise AssertionError('server failed to start')
            try:
                return Client(base, state / 'loopback.pem').request('/healthz')['ok']
            except OSError:
                return False
        wait_for(healthy, 'HTTPS listener')
        return edge

    def bind(data, link, success=True):
        p = subprocess.run([binary, 'bind', '--state-dir', data, '--name', 'workstation', '--stdin', '--yes', '--json'],
                           input=link+'\n', text=True, env=env, capture_output=True, timeout=25)
        assert link not in p.stdout+p.stderr
        reply = json.loads(p.stdout)
        assert (p.returncode == 0) == success and reply['ok'] == success, reply.get('error', 'bind')
        return reply

    try:
        edge = start_edge()
        clients = []
        for letter in ('a', 'b'):
            folder = root / letter
            data = folder / 'state'
            workspace = folder / 'workspace'
            workspace.mkdir(parents=True)
            c = Client(base, state/'loopback.pem')
            c.login = {'email': letter+'@example.test', 'password': secrets.token_urlsafe(28)}
            c.marker = secrets.token_hex(18)
            c.exec_granted = letter == 'a'
            (workspace/'marker.txt').write_text(c.marker)
            cfg = {'schema_version': 2, 'node': {'name': 'workstation', 'roles': ['agent']},
                   'mesh': {'lan': {'enabled': True, 'mdns': False}, 'tailnet': {'enabled': False}},
                   'agent': {'default_cwd': str(workspace), 'cwd_policy': {'allow': [str(workspace)]},
                             'authz': {'tag:ingress': {'tools': ['fs.read', 'sys.info'], 'backends': []}}}}
            if letter == 'a':
                cfg['agent']['authz']['tag:ingress']['tools'] += ['fs_download', 'fs_upload', 'exec_run', 'pty_*']
                cfg['agent']['pty'] = {'default_shell': '/bin/sh'}
            config = folder/'xmesh.yaml'
            config.write_text(json.dumps(cfg))
            node = launch(binary, 'serve', '--local', '--listen', '127.0.0.1:0', '--state-dir', data, '--config', config)
            account = c.request('/v1/signup', c.login, status=(200, 201))
            link = c.request('/v1/bootstrap', {}, status=(200, 201))['url']
            reply = bind(data, link)
            assert node.poll() is None, 'node stopped during binding'
            assert reply['tenant_id'] == account['tenant_id']
            c.device = reply['device_id']
            wait_for(lambda: c.online() == [c.device], 'outbound relay '+letter)
            bind(root / ('other-'+letter), link, False)
            raw_token = parse_qs(urlsplit(link).query)['token'][0]
            assert raw_token.encode() not in (state/'enrollments.json').read_bytes()
            c.oauth()
            count = c.check_data()
            def correlated():
                return any(c.trace.encode() in f.read_bytes() for f in (data/'audit').glob('*.jsonl'))
            wait_for(correlated, 'tool trace in local audit', 4)
            outside = folder / 'protected-demo.txt'
            outside.write_text('outside-workspace')
            assert c.dispatch('fs_read', {'path': str(outside)})['result'].get('isError')

            emit('tenant_'+letter, {'alias': 'workstation', 'online': True, 'device': c.device[:16], 'read_back': hashlib.sha256(c.marker.encode()).hexdigest()[:12], 'tools': count, 'outside_workspace': 'denied', 'trace_in_agent_audit': True})
            clients.append(c)
        a, b = clients
        assert a.device != b.device and a.path != b.path
        a.request(b.path, {}, bearer=a.bearer, mcp=True, status=(401,))
        a.request('/v1/revoke', {'device_id': b.device}, status=(404,))
        assert b.online() == [b.device]
        emit('isolation', {'cross_tenant_oauth': 401, 'cross_tenant_revoke': 404, 'redeem_other_key': 'rejected'})
        first = a.overview()['usage']
        assert first['requests'] >= 2 and first['rx_bytes'] > 0 and first['tx_bytes'] > 0
        emit('metering', {key: first[key] for key in ('plan', 'requests', 'rx_bytes', 'tx_bytes')})
        for surface in ('unified', 'compact'):
            stop(edge)
            before = time.monotonic()
            edge = start_edge(surface)
            for c in clients:
                c.surface = surface
                wait_for(lambda: c.online() == [c.device], 'relay after server restart', 36)
                c.oauth()
                c.check_data()
            assert a.overview()['usage']['requests'] > first['requests']
            emit('restart', {'surface': surface, 'reconnected_devices': 2,
                             'read_back': True, 'elapsed_seconds': round(time.monotonic()-before, 2)})
        upload = {'path': 'ungranted.bin', 'data': 'eA==', 'sha256': hashlib.sha256(b'x').hexdigest()}
        assert a.call('fs_upload', upload)['sha256'] == upload['sha256']
        refusal = b.dispatch('fs_upload', upload)['result']
        assert refusal.get('isError') and refusal['structuredContent']['error'] == 'invalid_or_unavailable_target'
        assert not (root/'b/workspace/ungranted.bin').exists()
        emit('authorized_tools', dict(a.extended(root), local_policy_other_node='denied'))
        a.request('/v1/revoke', {'device_id': a.device})
        reply = a.read()
        assert 'error' in reply or reply['result'].get('isError'), 'old session retained access'
        assert not a.overview()['devices'] and b.online() == [b.device]
        b.check_data()
        emit('revoked', {'existing_mcp_call': 'denied', 'other_tenant_read': 'passed'})
        subprocess.run([binary, 'unbind', '--state-dir', root/'b/state', '--json'], check=True, env=env, capture_output=True, timeout=15)
        wait_for(lambda: not b.online(), 'local unbind')
        b.request('/v1/logout', {})
        b.request('/v1/me', status=(401,))
        b.request('/v1/login', b.login)
        assert len(b.overview()['devices']) == 1
        for f in state.rglob('*.json'):
            raw = f.read_bytes()
            assert all(c.marker.encode() not in raw and c.bearer.encode() not in raw for c in clients), 'sensitive payload in server state'
        emit('local_unbind', {'device_offline': True, 'old_console_session': 401, 'login_again': True, 'no_marker_or_bearer_in_state': True})
    finally:
        for p in reversed(processes):
            stop(p)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--server', type=Path, required=True)
    parser.add_argument('--binary', type=Path, required=True)
    args = parser.parse_args()
    if not __debug__:
        raise SystemExit('enable Python assertions for acceptance')
    with tempfile.TemporaryDirectory(prefix='xh-') as temp:
        accept(Path(temp).resolve(), args.server.resolve(), args.binary.resolve(),
               lambda phase, evidence: print(json.dumps({'phase': phase, **evidence}), flush=True))
    print(json.dumps({'result': 'PASS'}))
