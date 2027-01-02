// Reads a PDF in the browser: the text of its pages, and a picture of each page
// that has next to none. Loaded only once a PDF is chosen.
import { GlobalWorkerOptions, getDocument } from './pdf/pdf.mjs';

GlobalWorkerOptions.workerSrc = '/portal/pdf/pdf.worker.mjs';

const MIN_TEXT = 20;
const EDGE = 1568; // what providers keep of a page anyway
const MAX_PAGES = 500;
const MAX_SCANS = 20;
const SCAN_TOTAL = 12 << 20;
const MAX_VIEW = 3584 << 10;
const MAX_THUMB = 48 << 10;
const MAX_TEXT = 25 << 20;
// Larger pictures inside a page are left out: a small file can declare one that
// takes gigabytes to decode. A 600 dpi A3 scan is about 70 million pixels.
const MAX_IMAGE = 1e8;

// The character maps of CJK fonts travel as one file.
let maps;
function characterMaps() {
  if (!maps) {
    maps = (async () => {
      const res = await fetch('/portal/pdf/cmaps.bin', { credentials: 'same-origin' });
      if (!res.ok) throw new Error('cmaps');
      const bytes = new Uint8Array(await res.arrayBuffer());
      const length = new DataView(bytes.buffer).getUint32(0, true);
      const index = JSON.parse(new TextDecoder().decode(bytes.subarray(4, 4 + length)));
      return name => {
        const [offset, size] = index[name];
        return bytes.slice(4 + length + offset, 4 + length + offset + size);
      };
    })();
    maps.catch(() => { maps = undefined; });
  }
  return maps;
}

// The worker may not fetch, so the page hands it what it asks for. Standard
// fonts come from the system, and WebAssembly is refused by the page's policy,
// which makes the reader import the script decoders instead.
class Data {
  async fetch({ kind, filename }) {
    if (kind !== 'cMapUrl') throw new Error(`${kind} is not served`);
    return (await characterMaps())(filename);
  }
}

async function render(page, edge, signal) {
  const base = page.getViewport({ scale: 1 });
  const viewport = page.getViewport({ scale: edge / Math.max(base.width, base.height) });
  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.floor(viewport.width));
  canvas.height = Math.max(1, Math.floor(viewport.height));
  const task = page.render({ canvas, viewport });
  const cancel = () => task.cancel();
  signal.addEventListener('abort', cancel, { once: true });
  try { await task.promise; }
  finally { signal.removeEventListener('abort', cancel); }
  return canvas;
}

// A page with nothing on it, which is also what a left-out picture leaves.
function isBlank(canvas) {
  const { data } = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height);
  for (let i = 0; i < data.length; i += 4) {
    if (data[i] < 250 || data[i + 1] < 250 || data[i + 2] < 250) return false;
  }
  return true;
}

async function textOf(page) {
  const { items } = await page.getTextContent();
  return items.map(item => item.str === undefined ? '' : item.str + (item.hasEOL ? '\n' : ''))
    .join('').replaceAll('\0', '').trim();
}

// Filled form fields and text boxes are not part of the page text.
async function filledOf(page) {
  const fields = new Map(), notes = [];
  for (const a of await page.getAnnotations()) {
    if (a.subtype === 'FreeText') {
      const note = a.contentsObj?.str || a.textContent?.join('\n');
      if (note?.trim()) notes.push(note.trim());
    } else if (a.subtype === 'Widget' && !a.pushButton) {
      // Buttons say Off when nothing is chosen; choices name export values.
      const shown = v => a.options?.find(o => o.exportValue === v)?.displayValue ?? v;
      const values = [a.fieldValue].flat().filter(v => typeof v === 'string' && v.trim() && !((a.checkBox || a.radioButton) && v === 'Off'));
      if (values.length) fields.set(a.fieldName, `${a.alternativeText || a.fieldName || '未命名'}：${a.checkBox ? '已勾选' : values.map(shown).join('、')}`);
    }
  }
  return [
    fields.size ? `【本页表单里填写的内容】\n${[...fields.values()].join('\n')}` : '',
    notes.length ? `【本页的文字批注】\n${notes.join('\n')}` : '',
  ].filter(Boolean).join('\n').replaceAll('\0', '');
}

// ranges writes page numbers as 3、5–8.
export function ranges(pages) {
  const out = [];
  for (let i = 0, j; i < pages.length; i = j + 1) {
    for (j = i; pages[j + 1] === pages[j] + 1; j++);
    out.push(i === j ? `${pages[i]}` : `${pages[i]}–${pages[j]}`);
  }
  return out.join('、');
}

// readPDF returns the extracted text as a blob, the scanned pages as pictures,
// the page numbers of scans left out and of pictures that came out blank, and a thumbnail of the first page.
// encode turns a canvas into an image within a size limit.
export async function readPDF(bytes, { password, signal, progress, encode }) {
  signal.throwIfAborted();
  const task = getDocument({
    data: bytes.slice(), password, BinaryDataFactory: Data, useWorkerFetch: false, cMapUrl: '/portal/pdf/',
    wasmUrl: '/portal/pdf/', disableWorkerRendering: true, isOffscreenCanvasSupported: false, enableXfa: false,
    maxImageSize: MAX_IMAGE,
  });
  const stop = () => task.destroy();
  signal.addEventListener('abort', stop, { once: true });
  try {
    const doc = await task.promise;
    const count = doc.numPages;
    if (count > MAX_PAGES) throw { code: 'pdf_long' };
    const texts = [], scans = [];
    let filled = false;
    for (let n = 1; n <= count; n++) {
      signal.throwIfAborted();
      progress?.(n - 1, count);
      const page = await doc.getPage(n);
      const text = await textOf(page);
      // What was typed into a scan does not make it readable without its picture.
      if (text.replace(/\s/g, '').length < MIN_TEXT) scans.push(n);
      const added = await filledOf(page);
      filled ||= Boolean(added);
      texts.push([text, added].filter(Boolean).join('\n'));
      page.cleanup();
    }
    const shown = scans.slice(0, MAX_SCANS), omitted = scans.slice(MAX_SCANS);
    // Together the scans must stay within what one message may carry.
    const room = Math.min(MAX_VIEW, Math.floor(SCAN_TOTAL / Math.max(1, shown.length)));
    const pictures = [], blank = [];
    for (const [i, n] of shown.entries()) {
      signal.throwIfAborted();
      progress?.(i, shown.length, true);
      const page = await doc.getPage(n);
      const canvas = await render(page, EDGE, signal);
      if (isBlank(canvas)) blank.push(n);
      pictures.push({ page: n, ...await encode(canvas, EDGE, room, 'image/jpeg', '#fff') });
      page.cleanup();
    }
    let thumb;
    try {
      const first = await render(await doc.getPage(1), 320, signal);
      thumb = await encode(first, 320, MAX_THUMB, 'image/jpeg', '#fff');
    } catch { signal.throwIfAborted(); }
    let text = null;
    // A file of scans alone says nothing beyond its pictures.
    if (filled || omitted.length || texts.some((t, i) => t && !scans.includes(i + 1))) {
      let body = texts.map((t, i) => {
        const note = omitted.includes(i + 1) ? '（扫描页，没有附上图片）' : shown.includes(i + 1) ? '（扫描页，图片另附）' : '';
        return `--- 第 ${i + 1} 页 ---\n${[t, note].filter(Boolean).join('\n')}`;
      }).join('\n\n');
      // Three bytes a character at most keeps this within the text limit.
      if (new Blob([body]).size > MAX_TEXT) body = body.slice(0, MAX_TEXT / 4) + '\n（后面的文字太长，没有带上）';
      text = new Blob([body], { type: 'text/plain' });
    }
    return { pages: count, text, scans: pictures, omitted, blank, thumb };
  } catch (err) {
    signal.throwIfAborted();
    if (err?.name === 'PasswordException') throw { code: 'pdf_password', wrong: err.code === 2 };
    if (err?.code === 'pdf_long') throw err;
    throw { code: 'pdf_invalid' };
  } finally {
    signal.removeEventListener('abort', stop);
    await task.destroy();
  }
}
