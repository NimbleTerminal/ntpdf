import { BoobaTerminal, installActionBar, installRendererHud, parseRendererFromURL } from './booba/booba.js';

const MAX_PDF_BYTES = 64 * 1024 * 1024;
const HANDOFF_DB = 'ntpdf-handoff-v1';
const HANDOFF_STORE = 'pending';
const HANDOFF_KEY = 'dropped-pdf';

const demos = {
  gallery: 'Document gallery',
  report: 'Live report builder',
  inspector: 'Side-by-side inspector',
  pagedims: 'Aspect-matched viewport',
  pdfview: 'PDF viewer',
};
const help = {
  gallery: 'd: next doc · n/p: next/prev page · m: image/text · f: fit mode · +/-: zoom · arrows: pan · g: glyph/kitty · r: reset · q: quit · or drop a PDF.',
  report: 't: bar/line · d: dataset · c: theme · v: vary values · n/p: page · m: image/text · f: fit mode · g: glyph/kitty · r: reset · q: quit · or drop a PDF.',
  inspector: 'd: next doc · n/p: next/prev page · f: fit mode · +/-: zoom · arrows: pan · g: glyph/kitty · r: reset · q: quit · or drop a PDF.',
  pagedims: 'n/p: next/prev page (16:9 / Letter / 1:1) · a: aspect lock · m: image/text · g: glyph/kitty · r: reset · q: quit · or drop a PDF.',
  pdfview: 'o: open/drop pdf · n/p: next/prev page · m: image/text · f: fit mode · +/-: zoom · arrows: pan · g: glyph/kitty · 0: reset · q: quit.',
};

const requested = new URLSearchParams(location.search).get('demo');
const demo = Object.hasOwn(demos, requested) ? requested : 'gallery';
const status = document.querySelector('#status');
const openBtn = document.querySelector('#open-pdf');
const pdfInput = document.querySelector('#pdf-input');
const dropZone = document.querySelector('#drop-zone');
const dropOverlay = document.querySelector('#drop-overlay');

document.querySelector('#title').textContent = demos[demo];
document.title = `${demos[demo]} · ntpdf`;
const restart = new URL(location.href);
restart.searchParams.set('demo', demo);
document.querySelector('#restart').href = restart.href;
for (const link of document.querySelectorAll('[data-demo]')) {
  if (link.dataset.demo === demo) link.setAttribute('aria-current', 'page');
}
document.querySelector('#help').textContent = help[demo];

function cleanLabel(name) {
  return String(name || 'document.pdf').replace(/[\u0000-\u001f\u007f-\u009f]/g, ' ').trim() || 'document.pdf';
}

function setStatusError(message) {
  status.dataset.error = '';
  status.textContent = message;
}

function setStatusInfo(message) {
  delete status.dataset.error;
  status.textContent = message;
}

function failed(error) {
  setStatusError(`Could not run the demo: ${error.message}. Try Restart.`);
  console.error(error);
}

function openHandoffDB() {
  return new Promise((resolve, reject) => {
    if (typeof indexedDB === 'undefined') {
      reject(new Error('IndexedDB unavailable'));
      return;
    }
    const req = indexedDB.open(HANDOFF_DB, 1);
    req.onupgradeneeded = () => {
      if (!req.result.objectStoreNames.contains(HANDOFF_STORE)) {
        req.result.createObjectStore(HANDOFF_STORE);
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error || new Error('IndexedDB open failed'));
  });
}

async function stashPendingPDF(name, bytes) {
  const db = await openHandoffDB();
  try {
    await new Promise((resolve, reject) => {
      const tx = db.transaction(HANDOFF_STORE, 'readwrite');
      tx.objectStore(HANDOFF_STORE).put({ name, bytes }, HANDOFF_KEY);
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error || new Error('IndexedDB write failed'));
    });
  } finally {
    db.close();
  }
}

async function takePendingPDF() {
  try {
    const db = await openHandoffDB();
    try {
      return await new Promise(resolve => {
        const tx = db.transaction(HANDOFF_STORE, 'readwrite');
        const store = tx.objectStore(HANDOFF_STORE);
        const getReq = store.get(HANDOFF_KEY);
        let value = null;
        getReq.onsuccess = () => {
          value = getReq.result || null;
          if (value) store.delete(HANDOFF_KEY);
        };
        tx.oncomplete = () => resolve(value);
        tx.onerror = () => resolve(null);
      });
    } finally {
      db.close();
    }
  } catch {
    return null;
  }
}

let activeTerminal = null;

function deliverToViewer(name, bytes) {
  const label = cleanLabel(name);
  if (typeof globalThis.ntpdf_open_pdf === 'function') {
    const ok = globalThis.ntpdf_open_pdf(label, bytes);
    if (ok) {
      setStatusInfo(`Opened ${label} locally in your browser (${(bytes.byteLength / 1024).toFixed(1)} KiB). Zero bytes uploaded.`);
      activeTerminal?.focus();
    }
    return ok;
  }
  return false;
}

async function handleSelectedFile(file) {
  if (!file) return;
  const label = cleanLabel(file.name);
  if (file.size <= 0) {
    setStatusError(`Cannot open ${label}: file is empty.`);
    return;
  }
  if (file.size > MAX_PDF_BYTES) {
    setStatusError(`Cannot open ${label}: ${(file.size / (1024 * 1024)).toFixed(1)} MiB exceeds the 64 MiB browser demo cap.`);
    return;
  }
  const bytes = new Uint8Array(await file.arrayBuffer());
  if (deliverToViewer(label, bytes)) return;

  // Switch to the PDF viewer tab and hand off the file locally via IndexedDB.
  try {
    await stashPendingPDF(label, bytes);
    const target = new URL(location.href);
    target.searchParams.set('demo', 'pdfview');
    location.href = target.href;
  } catch {
    setStatusError('Switch to the PDF viewer tab first to open a local PDF.');
  }
}

globalThis.ntpdf_pick_pdf = () => pdfInput?.click();
openBtn?.addEventListener('click', () => pdfInput?.click());
pdfInput?.addEventListener('change', () => {
  const file = pdfInput.files?.[0];
  pdfInput.value = '';
  if (file) handleSelectedFile(file).catch(failed);
});

let dragDepth = 0;
function setDropVisual(active) {
  if (!dropZone || !dropOverlay) return;
  if (active) {
    dropZone.dataset.dropActive = '';
    dropOverlay.hidden = false;
  } else {
    delete dropZone.dataset.dropActive;
    dropOverlay.hidden = true;
  }
}

function hasDraggedFiles(event) {
  const types = event.dataTransfer?.types;
  return Boolean(types && Array.from(types).includes('Files'));
}

window.addEventListener('dragenter', event => {
  if (!hasDraggedFiles(event)) return;
  event.preventDefault();
  dragDepth++;
  setDropVisual(true);
});
window.addEventListener('dragover', event => {
  if (!hasDraggedFiles(event)) return;
  event.preventDefault();
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy';
  setDropVisual(true);
});
window.addEventListener('dragleave', event => {
  if (!hasDraggedFiles(event)) return;
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) setDropVisual(false);
});
window.addEventListener('dragend', () => {
  dragDepth = 0;
  setDropVisual(false);
});
window.addEventListener('blur', () => {
  dragDepth = 0;
  setDropVisual(false);
});
window.addEventListener('drop', event => {
  if (!hasDraggedFiles(event)) return;
  event.preventDefault();
  dragDepth = 0;
  setDropVisual(false);
  const file = event.dataTransfer?.files?.[0];
  if (file) handleSelectedFile(file).catch(failed);
});

async function loadDemoWasm(go) {
  const response = await fetch(`demos/${demo}.wasm`);
  if (!response.ok) throw new Error(`Download failed (${response.status})`);
  const { instance } = await WebAssembly.instantiateStreaming(response, go.importObject);
  return instance;
}

async function main() {
  setStatusInfo('Starting terminal…');
  const go = new Go();
  const terminal = new BoobaTerminal('terminal', { renderer: parseRendererFromURL(), allowOSC7501Actions: true });
  activeTerminal = terminal;

  // Initialize ntwebterm (ghostty-vt.wasm + WebGPU/WebGL renderer +
  // ghosttyKittySharedMemory) in parallel with compiling the demo WASM binary,
  // BEFORE starting the Go runtime so ntpicture's 250ms Kitty capability probe
  // never races cold WebGPU or WASM initialization.
  const [, instance] = await Promise.all([
    terminal.init(),
    loadDemoWasm(go),
  ]);

  terminal.setActionKeyEncoder({
    canEncode: gesture => terminal.encodeKey(gesture) !== null,
    encode: gesture => terminal.encodeKey(gesture),
  });
  installActionBar(terminal.actions, {
    parent: document.querySelector('#controls'),
    openKeyboard: () => terminal.focus(),
    onLayout: () => terminal.fitAddon?.fit(),
  });
  terminal.onActionError = failed;
  window.addEventListener('pagehide', () => terminal.dispose(), { once: true });
  installRendererHud(terminal.term, {
    parent: document.querySelector('.terminal-frame'),
    position: 'absolute',
    bindToggleHotkey: false,
  });

  const running = go.run(instance);
  running.then(() => { setStatusInfo('Session ended. Choose Restart to run again.'); }, failed);
  terminal.connectWasm();
  queueMicrotask(() => terminal.adapter?.poll?.());
  terminal.focus();

  if (demo === 'pdfview') {
    const pending = await takePendingPDF();
    if (pending?.bytes) {
      for (let i = 0; i < 50 && typeof globalThis.ntpdf_open_pdf !== 'function'; i++) {
        await new Promise(r => setTimeout(r, 20));
      }
      if (deliverToViewer(pending.name, new Uint8Array(pending.bytes))) return;
    }
    setStatusInfo('Running locally in your browser. Drop a PDF or choose Open PDF… — bytes never leave your device.');
  } else {
    setStatusInfo('Running locally in your browser. Drop a PDF anywhere to open it in the PDF viewer.');
  }
}
main().catch(failed);
