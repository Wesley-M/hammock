// Hammock's half inside Chrome. It asks the Hammock agent on this computer
// for work, and does a few things for it: open one window, take over a tab
// you point it at, pass DevTools commands to that one tab, and let go again.
const PORT = 7878;
const VERSION = "dev";
const BASE = 'http://127.0.0.1:' + PORT;
const HEAD = { 'X-Hammock-Ext': '1', 'Content-Type': 'application/json' };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

let running = false;
// The tab Hammock controls. "owned" means Hammock opened its window, so
// closing closes it; a tab that was taken over is only let go.
let tabId = null, winId = null, owned = false, priv = false, restored = false;

async function restore() {
  if (restored) return;
  const s = await chrome.storage.session.get(['tabId', 'winId', 'owned', 'priv']);
  tabId = s.tabId ?? null; winId = s.winId ?? null; owned = !!s.owned; priv = !!s.priv; restored = true;
}
const remember = () => chrome.storage.session.set({ tabId, winId, owned, priv });
// Private windows need "Allow in Incognito" switched on for this extension.
const canPrivate = () => new Promise((done) => chrome.extension.isAllowedIncognitoAccess(done));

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

async function attach() {
  try { await chrome.debugger.attach({ tabId }, '1.3'); }
  catch (e) { if (!/already attached/i.test(String(e && e.message))) throw e; }
}

// shut: also close a tab that was taken over (the phone asked to close it).
async function letGo(shut) {
  const t = tabId, w = winId, mine = owned;
  tabId = null; winId = null; owned = false; priv = false; await remember();
  if (t != null) { try { await chrome.debugger.detach({ tabId: t }); } catch (e) {} }
  if (mine && w != null) { try { await chrome.windows.remove(w); } catch (e) {} }
  else if (shut && t != null) { try { await chrome.tabs.remove(t); } catch (e) {} }
}

async function open(c) {
  // Web pages open in a private (Incognito) window when Chrome allows it;
  // services open in the normal one, where you are signed in.
  const wantPrivate = !!c.private && (await canPrivate());
  if ((await tabAlive()) && owned && priv !== wantPrivate) await letGo(false);
  if (!(await tabAlive())) {
    const win = await chrome.windows.create({ url: 'about:blank', focused: true, state: c.fullscreen ? 'fullscreen' : 'normal', incognito: wantPrivate });
    winId = win.id; tabId = win.tabs[0].id; owned = true; priv = wantPrivate;
    await remember();
  } else {
    await chrome.windows.update(winId, { focused: true });
    await chrome.tabs.update(tabId, { active: true });
  }
  await attach();
  return { ua: navigator.userAgent, private: owned && priv };
}

// The pages open in this Chrome, for "take over a tab".
async function tabs() {
  const all = await chrome.tabs.query({});
  return {
    total: all.length, seen: all.filter((t) => !!t.url).length,
    tabs: all.filter((t) => /^https?:/.test(t.url || ''))
      .map((t) => ({ id: t.id, title: t.title || '', url: t.url, icon: /^https?:/.test(t.favIconUrl || '') ? t.favIconUrl : '', active: !!t.active, audible: !!t.audible, current: t.id === tabId })),
  };
}

async function adopt(c) {
  const t = await chrome.tabs.get(c.tab);
  if (tabId !== t.id) await letGo(false);
  tabId = t.id; winId = t.windowId; owned = false; priv = !!t.incognito; await remember();
  await chrome.windows.update(winId, { focused: true });
  await chrome.tabs.update(tabId, { active: true });
  await attach();
  return { title: t.title || '', url: t.url || '' };
}

async function status() {
  const alive = await tabAlive();
  if (!alive) return { open: false };
  const t = await chrome.tabs.get(tabId);
  await attach();
  return { open: true, owned, title: t.title || '', url: t.url || '' };
}

async function handle(c) {
  let result = null, error = '';
  try {
    await restore();
    if (c.op === 'open') result = await open(c);
    else if (c.op === 'close') { await letGo(true); result = {}; }
    else if (c.op === 'focus') { if (await tabAlive()) { await chrome.windows.update(winId, { focused: true }); await chrome.tabs.update(tabId, { active: true }); } result = {}; }
    else if (c.op === 'screen') {
      // The whole window in full screen: needs no permission from the page.
      if (!(await tabAlive())) throw new Error('no window is open');
      const w = await chrome.windows.get(winId), s = await chrome.storage.session.get('before');
      if (c.fullscreen) {
        if (w.state !== 'fullscreen') { await chrome.storage.session.set({ before: w.state }); await chrome.windows.update(winId, { state: 'fullscreen' }); }
      } else if (w.state === 'fullscreen') await chrome.windows.update(winId, { state: s.before && s.before !== 'fullscreen' && s.before !== 'minimized' ? s.before : 'normal' });
      result = {};
    }
    else if (c.op === 'tabs') result = await tabs();
    else if (c.op === 'adopt') result = await adopt(c);
    else if (c.op === 'status') result = await status();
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
  tabId = null; winId = null; owned = false; await remember();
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
      const r = await fetch(BASE + '/ext/poll?id=' + chrome.runtime.id + '&private=' + ((await canPrivate()) ? 1 : 0), { headers: HEAD, cache: 'no-store' });
      if (!r.ok) throw new Error('agent said ' + r.status);
      const j = await r.json();
      if (!(await trusted(j.token))) { await sleep(5000); continue; }
      // The agent wrote a newer copy of this extension to disk: load it,
      // but never while a tab is being controlled.
      await restore();
      if (j.ext && j.ext !== VERSION && VERSION !== 'dev' && tabId == null && !(j.cmds || []).length) { chrome.runtime.reload(); return; }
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
