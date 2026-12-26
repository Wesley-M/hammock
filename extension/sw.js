// Hammock's half inside Chrome. It asks the Hammock agent on this computer
// for work, and does only three things for it: open one window, pass DevTools
// commands to that window's tab, and close it. It never touches other tabs.
const PORT = 7878;
const BASE = 'http://127.0.0.1:' + PORT;
const HEAD = { 'X-Hammock-Ext': '1', 'Content-Type': 'application/json' };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

let running = false;
let tabId = null, winId = null, restored = false;

async function restore() {
  if (restored) return;
  const s = await chrome.storage.session.get(['tabId', 'winId']);
  tabId = s.tabId ?? null; winId = s.winId ?? null; restored = true;
}
const remember = () => chrome.storage.session.set({ tabId, winId });

// The agent proves itself with a token. The first one seen is kept; anything
// else answering on this port later is ignored. Clicking the extension's
// icon forgets it (needed only if Hammock's data folder was deleted).
async function trusted(token) {
  if (!token) return false;
  const { pin } = await chrome.storage.local.get('pin');
  if (!pin) { await chrome.storage.local.set({ pin: token }); return true; }
  return pin === token;
}
chrome.action.onClicked.addListener(async () => { await chrome.storage.local.remove('pin'); loop(); });

async function push(body) {
  try { await fetch(BASE + '/ext/push', { method: 'POST', headers: HEAD, body: JSON.stringify(body) }); } catch (e) {}
}

async function tabAlive() {
  if (tabId == null) return false;
  try { await chrome.tabs.get(tabId); return true; } catch (e) { return false; }
}

async function open(c) {
  if (!(await tabAlive())) {
    const win = await chrome.windows.create({ url: 'about:blank', focused: true, state: c.fullscreen ? 'fullscreen' : 'normal' });
    winId = win.id; tabId = win.tabs[0].id;
    await remember();
  } else {
    await chrome.windows.update(winId, { focused: true });
    await chrome.tabs.update(tabId, { active: true });
  }
  try { await chrome.debugger.attach({ tabId }, '1.3'); }
  catch (e) { if (!/already attached/i.test(String(e && e.message))) throw e; }
  return { ua: navigator.userAgent };
}

async function close() {
  const t = tabId, w = winId;
  tabId = null; winId = null; await remember();
  if (t != null) { try { await chrome.debugger.detach({ tabId: t }); } catch (e) {} }
  if (w != null) { try { await chrome.windows.remove(w); } catch (e) {} }
  return {};
}

async function handle(c) {
  let result = null, error = '';
  try {
    await restore();
    if (c.op === 'open') result = await open(c);
    else if (c.op === 'close') result = await close();
    else if (c.op === 'cdp') {
      if (tabId == null) throw new Error('no window is open');
      const target = c.session ? { tabId, sessionId: c.session } : { tabId };
      result = await chrome.debugger.sendCommand(target, c.method, c.params || {});
    } else throw new Error('unknown op ' + c.op);
  } catch (e) { error = String((e && e.message) || e); }
  push({ results: [{ id: c.id, result: result ?? {}, error }] });
}

chrome.debugger.onEvent.addListener((source, method, params) => {
  if (source.tabId !== tabId || !method.startsWith('Target.')) return;
  push({ events: [{ event: 'cdp', method, params, session: source.sessionId || '' }] });
});
const gone = async (id) => {
  await restore();
  if (id !== tabId) return;
  tabId = null; winId = null; await remember();
  push({ events: [{ event: 'closed' }] });
};
chrome.debugger.onDetach.addListener((source) => { if (!source.sessionId) gone(source.tabId); });
chrome.tabs.onRemoved.addListener(gone);

async function loop() {
  if (running) return;
  running = true;
  try {
    for (;;) {
      await chrome.runtime.getPlatformInfo(); // keeps this worker awake while connected
      const r = await fetch(BASE + '/ext/poll', { headers: HEAD, cache: 'no-store' });
      if (!r.ok) throw new Error('agent said ' + r.status);
      const j = await r.json();
      if (!(await trusted(j.token))) { await sleep(5000); continue; }
      for (const c of j.cmds || []) handle(c);
    }
  } catch (e) {
    // No agent right now. The alarm below tries again.
  } finally { running = false; }
}

chrome.alarms.create('hammock', { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener(loop);
chrome.runtime.onStartup.addListener(loop);
chrome.runtime.onInstalled.addListener(loop);
loop();
