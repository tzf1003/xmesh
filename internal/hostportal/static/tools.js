import { el, group, icon, button, glyphButton, empty, announce, copy, search, payload, failure, promptAction } from './kit.js';

const titles = new Map(Object.entries({
  sys_info: '设备信息', fs_list: '列出目录', fs_stat: '文件属性', fs_read: '读取文件', fs_sha256: '文件校验',
  fs_glob: '查找文件', fs_grep: '搜索内容', fs_download: '下载文件', fs_upload: '上传文件',
  fs_write: '写入文件', fs_edit: '替换文本', fs_mkdir: '创建目录', fs_move: '移动文件', fs_delete: '删除文件',
}));
const safe = new Set(['sys_info', 'fs_list', 'fs_stat', 'fs_read', 'fs_sha256', 'fs_glob', 'fs_grep', 'fs_download']);
const labels = new Map(Object.entries({
  path: '路径', cwd: '工作目录', depth: '目录深度', content: '文件内容', offset: '起始行', limit: '结果上限',
  old_string: '原文', new_string: '新内容', expected_sha256: '预期 SHA-256', output_mode: '输出模式',
  recursive: '递归删除', parents: '自动创建父目录', from: '源路径', to: '目标路径', overwrite: '允许覆盖',
  show_hidden: '显示隐藏文件', pattern: '匹配模式', chunk_size: '分块大小（字节）', byte_offset: '字节偏移',
  transfer_id: '传输 ID', data: '数据（Base64）', force: '覆盖已有文件', final: '最后一块', sha256: '文件 SHA-256',
  ignore_case: '忽略大小写', include_ignored: '包含已忽略项', replace_all: '替换全部',
  head_limit: '匹配条数上限', glob: '文件匹配模式', type: '文件类型', context: '上下文行数', multiline: '多行匹配',
}));
const format = value => JSON.stringify(value, null, 2);
function sample(tool) {
  const args = Object.create(null);
  const schema = tool.inputSchema || {};
  for (const [name, spec] of Object.entries(schema.properties || {})) {
    if (spec?.default != null) args[name] = spec.default;
    else if (schema.required?.includes(name)) {
      const example = { string: '', integer: 1, number: 1, boolean: false, array: [], object: {} };
      args[name] = spec?.enum?.[0] ?? example[spec?.type] ?? null;
    }
  }
  if (tool.name === 'fs_list' || tool.name === 'fs_stat') args.path = '.';
  if (tool.name === 'fs_glob') args.pattern = '**/*';
  if (tool.name === 'fs_grep') Object.assign(args, { pattern: 'TODO', output_mode: 'files' });
  return args;
}

function parse(raw, schema, partial = false) {
  let args;
  try { args = JSON.parse(raw); } catch { throw new Error('JSON 格式有误，请检查引号、括号和逗号。'); }
  if (!args || typeof args !== 'object' || Array.isArray(args)) throw new Error('参数需要是一个 JSON 对象。');
  for (const key of partial ? [] : schema.required || []) {
    if (!Object.hasOwn(args, key)) throw new Error('请填写必填参数 ' + key);
  }
  for (const [key, value] of Object.entries(args)) {
    if (!Object.hasOwn(schema.properties || {}, key)) {
      if (schema.additionalProperties === false) throw new Error('工具没有此参数 · ' + key);
      continue;
    }
    const spec = schema.properties[key];
    const accepts = type => {
      if (type === 'array') return Array.isArray(value);
      if (type === 'object') return value && typeof value === 'object' && !Array.isArray(value);
      if (type === 'null') return value === null;
      if (type === 'integer') return Number.isSafeInteger(value);
      return typeof value === type;
    };
    if (spec?.type && ![spec.type].flat().some(accepts)) throw new Error(key + ' 需要 ' + spec.type + ' 类型的值。');
    if (spec?.enum && !spec.enum.includes(value)) throw new Error(key + ' 的值不在可选范围内。');
  }
  return args;
}

function formFields(tool, args) {
  const schema = tool.inputSchema, required = new Set(schema.required || []);
  const fields = group('tool-fields');
  const extra = el('details', 'tool-more', el('summary', '', '可选参数'));
  const advanced = group('tool-fields');
  extra.append(advanced);
  const getters = new Map();
  for (const [key, spec] of Object.entries(schema.properties || {})) {
    const type = spec.type, must = required.has(key);
    const value = args[key];
    const options = spec.enum || (type === 'boolean' ? [true, false] : key === 'output_mode' ? ['files', 'content', 'count'] : null);
    let input;
    if (options) {
      input = el('select', 'work-input');
      input.add(new Option(must ? '请选择' : '使用默认值', ''));
      for (const v of options) input.add(new Option(typeof v === 'boolean' ? v ? '是' : '否' : v, JSON.stringify(v)));
      if (value != null) input.value = JSON.stringify(value);
    } else {
      const large = ['content', 'old_string', 'new_string', 'data', 'object', 'array'].some(v => v === key || v === type);
      input = el(large ? 'textarea' : 'input', 'work-input');
      input.value = value == null ? '' : type === 'string' ? value : JSON.stringify(value);
      input.autocomplete = 'off';
      input.spellcheck = false;
      input.placeholder = key === 'path' ? '绝对路径或工作目录下的相对路径' : key === 'cwd' ? '留空使用默认目录' : type || 'JSON';
    }
    input.setAttribute('aria-label', key);
    const label = el('label', 'work-field', group('param-label', labels.get(key) || key, labels.has(key) ? el('code', '', key) : null,
      must ? el('small', 'is-required', '必填') : null), input, spec.description ? el('small', '', spec.description) : null);
    if (input.tagName === 'TEXTAREA') label.classList.add('wide');
    (must ? fields : advanced).append(label);
    if (!must && value !== undefined && value !== spec.default) extra.open = true;
    getters.set(key, partial => {
      if (input.value === '' && (!must || partial && type !== 'string')) return undefined;
      if (!partial && must && !input.value && !['content', 'data', 'new_string'].includes(key)) {
        input.focus();
        throw new Error('请填写 ' + (labels.get(key) || key));
      }
      if (type === 'string' && !options) return input.value;
      try { return JSON.parse(input.value); } catch { throw new Error(key + ' 的值需要符合 JSON 格式。'); }
    });
  }
  if (!getters.size) fields.append(el('p', 'wide', '此工具无需参数，可以直接运行。'));
  if (advanced.childElementCount) fields.append(extra);
  return {
    fields,
    read(partial = false) {
      const values = Object.assign(Object.create(null), args);
      for (const [key, getter] of getters) values[key] = getter(partial);
      return values;
    },
  };
}

function renderJSON(value) {
  const pre = el('pre', 'tool-output');
  pre.tabIndex = 0;
  const text = typeof value === 'string' ? value : format(value);
  // Large transfer payloads stay a single text node.
  if (text.length > 48000 || typeof value === 'string') pre.textContent = text;
  else {
    const tokens = /"(?:[^"\\]|\\.)*":?|\b(?:true|false|null)\b|-?\d[\d.eE+-]*/g;
    let end = 0;
    for (const match of text.matchAll(tokens)) {
      const token = match[0];
      pre.append(text.slice(end, match.index), el('span', token.endsWith(':') ? 'json-key' : token.startsWith('"') ? 'json-text' : 'json-value', token));
      end = match.index + token.length;
    }
    pre.append(text.slice(end));
  }
  return pre;
}

export function mountTools(root, client) {
  const { tools, signal, toast, hello, device } = client;
  const available = [...tools.values()].filter(t => !t.name.startsWith('pty_'));
  const category = t => hello.external?.includes(t.name) ? '其他工具' : safe.has(t.name) ? '只读' : '可写入';
  const order = [...titles.keys()];
  const rank = t => order.includes(t.name) ? order.indexOf(t.name) : order.length;
  available.sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
  if (!available.length) {
    root.append(group('card', empty('tune', '设备尚未开放可测试的工具', '在设备配置中检查工具开关，并核对平台权限。', button('设备配置', 'tune', client.manage))));
    return {};
  }
  let selected, form, rawMode = false, pending, disconnected = false, result, full = false;
  const history = [], drafts = new Map();
  const filter = search('搜索工具或功能'), query = filter.querySelector('input');
  const list = group('tool-list');
  const menu = group('tool-menu', group('work-row', el('h2', '', '本地工具'), el('span', 'work-count', available.length)), filter, list);
  const info = group('tool-info'), feedback = el('p', 'work-feedback');
  const raw = el('textarea', 'work-input tool-json');
  raw.setAttribute('aria-label', 'JSON 参数');
  raw.spellcheck = false;
  const formToggle = button('表单', null, () => changeMode(false));
  const jsonToggle = button('JSON', null, () => changeMode(true));
  const fields = group('tool-args'), resultView = group('tool-response');
  const restore = button('重置参数', 'restart', () => { drafts.delete(selected.name); select(selected); }, 'quiet');
  const run = button('运行测试', 'play', execute, 'primary');
  const cancel = button('取消调用', 'stop', () => pending?.abort());
  cancel.hidden = true;
  run.title = '运行测试 (⌘ / Ctrl + Enter)';
  const recent = el('select', 'tool-recent');
  recent.setAttribute('aria-label', '最近调用');
  recent.hidden = true;
  recent.addEventListener('change', () => {
    const entry = history[Number(recent.value)];
    if (entry) select(entry.tool, entry.args);
    recent.value = '';
  });
  const params = group('work-row', el('h3', '', '调用参数'), group('work-segment', formToggle, jsonToggle));
  const inputs = el('fieldset', 'tool-inputs', info, params, fields);
  const actions = group('work-row tool-actions', group('work-actions', restore, recent), group('work-actions', cancel, run));
  const editor = group('tool-editor', inputs, feedback, actions);
  root.append(group('tool-layout card', menu, group('tool-main', editor, resultView)));

  function drawList() {
    const term = query.value.trim().toLocaleLowerCase();
    list.replaceChildren();
    for (const type of ['只读', '可写入', '其他工具']) {
      const matches = available.filter(t => category(t) === type &&
        [t.name, titles.get(t.name), t.description].join(' ').toLocaleLowerCase().includes(term));
      if (!matches.length) continue;
      list.append(el('h3', '', type));
      for (const tool of matches) {
        const entry = button(null, null, () => { if (tool !== selected) select(tool); }, 'tool-entry');
        entry.append(icon(tool.name === 'sys_info' ? 'device' : tool.name.startsWith('fs_') ? 'file' : 'code'),
          group('', el('strong', '', titles.get(tool.name) || tool.name), el('code', '', tool.name)));
        entry.setAttribute('aria-pressed', String(tool === selected));
        entry.disabled = !!pending;
        list.append(entry);
      }
    }
    if (!list.childElementCount) list.append(el('p', '', '没有匹配的工具'));
  }

  function setArgs(args, rawOnly) {
    const schema = selected.inputSchema;
    const custom = !schema?.properties || Object.values(schema.properties).some(s => !s?.type || Array.isArray(s.type));
    rawMode = rawOnly || custom;
    formToggle.disabled = custom;
    formToggle.setAttribute('aria-pressed', String(!rawMode));
    jsonToggle.setAttribute('aria-pressed', String(rawMode));
    if (rawMode) {
      raw.value = typeof args === 'string' ? args : format(args);
      fields.replaceChildren(raw);
    } else {
      form = formFields(selected, args);
      fields.replaceChildren(form.fields);
    }
    announce(feedback);
  }
  function changeMode(next) {
    if (next === rawMode) return;
    try {
      setArgs(rawMode ? parse(raw.value, selected.inputSchema, true) : form.read(true), next);
    } catch (error) { announce(feedback, error.message, true); }
  }
  function select(tool, args) {
    if (selected && tool !== selected) {
      try { drafts.set(selected.name, rawMode ? raw.value : form.read(true)); } catch { /* Incomplete form. */ }
    }
    selected = tool;
    const badge = el('span', 'work-badge', category(tool));
    if (category(tool) !== '只读') badge.classList.add('caution');
    const schema = el('details', 'tool-schema', el('summary', '', '参数定义'), renderJSON(tool.inputSchema || {}));
    info.replaceChildren(group('work-row', group('work-actions', el('h2', '', tool.name), badge), schema),
      el('p', '', tool.description || titles.get(tool.name) || '本地工具'));
    const next = args || drafts.get(tool.name) || sample(tool);
    setArgs(next, typeof next === 'string');
    result = undefined;
    full = false;
    renderResult();
    drawList();
  }
  function renderResult() {
    const head = group('work-row', el('h3', '', '调用结果'));
    if (!result) {
      const blank = pending ? group('work-wait', icon('refresh'), '正在等待设备返回…') :
        group('tool-idle', icon('code'), '运行后在这里查看结果、耗时和追踪 ID');
      resultView.replaceChildren(head, blank);
      return;
    }
    const { reply, duration, problem } = result;
    const ok = !problem && !reply?.isError;
    const flag = el('span', 'work-badge' + (ok ? '' : ' bad'), ok ? '成功' : '失败');
    const trace = reply?._meta?.['xmesh/trace_id'];
    const content = problem || (full ? reply : payload(reply));
    const toggle = button(full ? '仅看结果' : '完整响应', 'code', () => { full = !full; renderResult(); }, 'quiet');
    toggle.hidden = !reply;
    head.append(group('work-actions', flag, el('span', 'work-note', duration + ' ms'), toggle,
      glyphButton('复制结果', 'copy', () => copy(typeof content === 'string' ? content : format(content), toast))));
    resultView.replaceChildren(head);
    if (reply?.isError) {
      const detail = payload(reply);
      const hint = el('p', 'work-feedback');
      announce(hint, failure(detail?.error, detail?.message || '请核对参数和设备返回的错误信息。').message, true);
      resultView.append(hint);
    }
    resultView.append(renderJSON(content));
    if (trace) resultView.append(group('tool-trace', '追踪 ID', el('code', '', trace), glyphButton('复制追踪 ID', 'copy', () => copy(trace, toast))));
  }
  async function execute() {
    if (pending || disconnected || signal.aborted) return;
    let args;
    try { args = parse(rawMode ? raw.value : format(form.read()), selected.inputSchema || {}); }
    catch (error) { announce(feedback, error.message, true); return; }
    if (category(selected) !== '只读' && !await promptAction({
      title: '确认在设备上运行？', body: [device.name, selected.name, args.path || args.from].filter(Boolean).join(' · ') +
        '。这次调用会在真实设备上执行，请核对参数。', label: '确认运行', danger: selected.name === 'fs_delete', signal,
    })) return;
    if (signal.aborted || pending || disconnected) return;
    pending = new AbortController();
    result = undefined;
    full = false;
    inputs.disabled = run.hidden = restore.disabled = recent.disabled = true;
    cancel.hidden = false;
    announce(feedback);
    drawList();
    renderResult();
    const started = performance.now();
    try {
      const reply = await client.call(selected.name, args, pending.signal);
      result = { reply };
    } catch (error) {
      result = { problem: error.name === 'AbortError' ? '已取消等待。请核对设备上的执行结果。' : error.message };
    } finally {
      if (category(selected) !== '只读') client.filesChanged();
      pending = undefined;
      inputs.disabled = run.hidden = restore.disabled = recent.disabled = false;
      cancel.hidden = true;
      run.disabled = disconnected;
    }
    if (signal.aborted) return;
    result.duration = Math.round(performance.now() - started);
    if (JSON.stringify(args).length <= 8192) {
      history.unshift({ args, tool: selected, success: !result.problem && !result.reply?.isError });
      history.length = Math.min(history.length, 8);
      recent.replaceChildren(new Option('最近调用', ''), ...history.map((h, i) => new Option((h.success ? '成功 · ' : '失败 · ') + h.tool.name, String(i))));
      recent.hidden = false;
    }
    drawList();
    renderResult();
    if (root.clientWidth < 700 && !root.hidden) resultView.scrollIntoView({ block: 'nearest' });
  }
  editor.addEventListener('keydown', event => {
    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
      event.preventDefault();
      execute();
    }
  });
  query.addEventListener('input', drawList);
  query.addEventListener('keydown', event => {
    if (event.key === 'Enter') list.querySelector('button')?.click();
  });
  select(available[0]);
  return {
    inspect(path) {
      if (pending) return toast('请等待当前调用完成。');
      query.value = '';
      select(tools.get('fs_list'), { path });
    },
    warning: () => pending && '设备仍在执行调用',
    disconnect() { disconnected = run.disabled = true; },
  };
}
