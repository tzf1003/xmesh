// The browser's own connection to one device's tools, shared by the workbench
// and the conversation's file cards.
import { failure } from './kit.js';

// One socket = one selected device. Never replay input when connectivity changes.
export function connect({ id, signal, ready, disconnected }) {
  const url = new URL('/v1/workspace', location.href);
  url.protocol = 'wss:';
  const ws = new WebSocket(url, 'xmesh-workspace-v1');
  const pending = new Map();
  let next = 0, connected = false, stopped = false;
  const deadline = setTimeout(() => stop(failure('device_unavailable')), 16000);
  function stop(reason) {
    if (stopped) return;
    stopped = true;
    clearTimeout(deadline);
    ws.close();
    for (const request of pending.values()) request.reject(failure('call_interrupted'));
    pending.clear();
    if (!signal.aborted) disconnected(reason);
  }
  signal.addEventListener('abort', () => stop(), { once: true });
  ws.addEventListener('close', () => stop(failure('disconnected', connected ?
    '连接已断开。写入或调用可能已执行，请核对结果后再试。' : '工作台连接失败，请检查网络和平台的 WebSocket 服务。')));
  ws.addEventListener('open', () => {
    if (!stopped) ws.send(JSON.stringify({ device_id: id }));
  });
  ws.addEventListener('message', event => {
    if (stopped) return;
    let data;
    try { data = JSON.parse(event.data); } catch { return stop(failure('invalid_response')); }
    if (data?.error === 'login_required' || data?.error && !data.id) return stop(failure(data.error));
    if (!connected) {
      if (data?.device_id !== id || !Array.isArray(data.tools)) return stop(failure('invalid_response'));
      connected = true;
      clearTimeout(deadline);
      ready(data, call);
      return;
    }
    const request = pending.get(data?.id);
    if (!request) return;
    pending.delete(data.id);
    if (data.error || !data.result) request.reject(failure(data.error));
    else request.resolve(data.result);
  });
  function call(tool, args = {}, abort) {
    return new Promise((resolve, reject) => {
      if (signal.aborted || abort?.aborted) return reject(new DOMException('已取消', 'AbortError'));
      if (stopped || !connected || ws.readyState !== WebSocket.OPEN) return reject(failure('device_unavailable'));
      const id = ++next;
      const raw = JSON.stringify({ id, tool, arguments: args });
      if (new TextEncoder().encode(raw).length > 2 * 1024 * 1024) return reject(failure('size', '单次请求超过 2 MiB，请分块传输文件。'));
      const cancel = () => {
        if (!pending.delete(id)) return;
        if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ cancel: id }));
        reject(new DOMException('已取消', 'AbortError'));
      };
      const finish = callback => value => {
        abort?.removeEventListener('abort', cancel);
        callback(value);
      };
      ws.send(raw);
      pending.set(id, { resolve: finish(resolve), reject: finish(reject) });
      abort?.addEventListener('abort', cancel, { once: true });
    });
  }
}
