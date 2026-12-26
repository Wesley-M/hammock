// Helpers evaluated inside the streaming site's page. Everything returns plain
// objects or booleans (never null/undefined) so the agent can decode them.
(() => {
  if (window.__h) return;
  const h = {};

  // The document plus every open shadow root and same-origin iframe inside it.
  const roots = () => {
    const out = [document];
    const walk = (r) => {
      for (const el of r.querySelectorAll('*')) {
        if (el.shadowRoot) { out.push(el.shadowRoot); walk(el.shadowRoot); }
        if (el.tagName === 'IFRAME') {
          try { const d = el.contentDocument; if (d) { out.push(d); walk(d); } } catch (e) {}
        }
      }
    };
    walk(document);
    return out;
  };
  h.all = (sel) => roots().flatMap((r) => [...r.querySelectorAll(sel)]);

  const visible = (el) => {
    const r = el.getBoundingClientRect();
    if (r.width < 2 || r.height < 2) return false;
    const s = (el.ownerDocument.defaultView || window).getComputedStyle(el);
    return s.visibility !== 'hidden' && s.display !== 'none';
  };

  // Centre of an element in top-level viewport coordinates.
  const center = (el) => {
    const r = el.getBoundingClientRect();
    let x = r.left + r.width / 2, y = r.top + r.height / 2;
    let w = el.ownerDocument.defaultView;
    try {
      while (w && w.frameElement) {
        const fr = w.frameElement.getBoundingClientRect();
        x += fr.left; y += fr.top;
        w = w.parent;
      }
    } catch (e) {}
    return { found: true, x, y, w: r.width, h: r.height, href: el.href || '' };
  };
  const none = (extra) => Object.assign({ found: false, x: 0, y: 0, w: 0, h: 0, href: '' }, extra || {});

  h.video = () => {
    let best = null, score = 0;
    for (const v of h.all('video')) {
      if (!(v.readyState > 0 || v.currentSrc || v.srcObject)) continue;
      const r = v.getBoundingClientRect();
      const s = (r.width * r.height + 1) * (v.paused ? 1 : 2);
      if (s > score) { best = v; score = s; }
    }
    return best;
  };

  // Netflix breaks if you set video.currentTime directly; use its own player.
  h.nf = () => {
    try {
      const vp = netflix.appContext.state.playerApp.getAPI().videoPlayer;
      const ids = vp.getAllPlayerSessionIds();
      const id = ids.find((x) => String(x).startsWith('watch')) || ids[0];
      return id ? vp.getVideoPlayerBySessionId(id) : null;
    } catch (e) { return null; }
  };

  // Disney+ plays through a short sliding window, so the video element's own
  // clock and length mean nothing there. Its player knows the real ones.
  h.dp = () => {
    try {
      const mp = document.querySelector('disney-web-player').mediaPlayer;
      const i = mp.timeline.info;
      return i && isFinite(i.playheadPositionMs) ? mp : null;
    } catch (e) { return null; }
  };
  // The clock and length to show: the site's own when it has them.
  h.clock = (v) => {
    const dp = h.dp();
    if (dp) { const i = dp.timeline.info; return { t: i.playheadPositionMs / 1000, d: i.hasEnd && i.programDurationMs > 0 ? i.programDurationMs / 1000 : 0 }; }
    return { t: v.currentTime || 0, d: isFinite(v.duration) ? v.duration : 0 };
  };

  h.state = () => {
    const titleEl = document.querySelector('[data-uia="video-title"]');
    const base = {
      has: false, t: 0, d: 0, paused: true, vol: 1, muted: false, ended: false, big: false,
      url: location.href,
      title: ((titleEl && titleEl.innerText) || document.title || '').trim().slice(0, 120),
    };
    const v = h.video();
    if (!v) return base;
    const r = v.getBoundingClientRect();
    const vw = (v.ownerDocument.defaultView || window).innerWidth || 1;
    return Object.assign(base, {
      has: true,
      t: h.clock(v).t,
      d: h.clock(v).d,
      paused: v.paused, vol: v.volume, muted: v.muted, ended: v.ended,
      big: r.width >= vw * 0.5,
    });
  };

  h.cmd = (name, arg, mode) => {
    const v = h.video();
    if (!v) return { ok: false, paused: true };
    const nf = mode === 'netflix' ? h.nf() : null;
    const play = () => { if (nf) nf.play(); else { const p = v.play(); if (p && p.catch) p.catch(() => {}); } };
    const pause = () => { if (nf) nf.pause(); else v.pause(); };
    const dp = h.dp(), at = h.clock(v);
    const seek = (t) => {
      t = Math.max(0, t);
      if (at.d > 0) t = Math.min(t, at.d - 1);
      if (mode === 'netflix') { if (!nf) return false; nf.seek(t * 1000); return true; }
      if (dp) { dp.seek(t * 1000); return true; }
      v.currentTime = t;
      return true;
    };
    let ok = true, paused = v.paused;
    switch (name) {
      case 'play': play(); paused = false; break;
      case 'pause': pause(); paused = true; break;
      case 'toggle': if (v.paused) { play(); paused = false; } else { pause(); paused = true; } break;
      case 'seekBy': ok = seek(at.t + arg); break;
      case 'seekTo': ok = seek(arg); break;
      case 'volBy': {
        const to = Math.min(1, Math.max(0, v.volume + arg));
        // Netflix's player puts its own volume back unless told through its API.
        if (nf && nf.setVolume) { try { nf.setMuted(false); nf.setVolume(to); break; } catch (e) {} }
        v.muted = false; v.volume = to; break;
      }
      case 'volTo': {
        const to = Math.min(1, Math.max(0, arg));
        if (nf && nf.setVolume) { try { nf.setMuted(false); nf.setVolume(to); break; } catch (e) {} }
        v.muted = false; v.volume = to; break;
      }
      case 'mute':
        if (nf && nf.setMuted) { try { nf.setMuted(!v.muted); break; } catch (e) {} }
        v.muted = !v.muted; break;
      default: ok = false;
    }
    return { ok, paused };
  };

  // Find the first tile of a rail by its heading text ("Continue Watching").
  // When nothing is found the page is scrolled a bit so lazy rails get loaded.
  h.rail = (textSrc, linkSrc) => {
    const re = new RegExp(textSrc, 'i');
    const linkRe = linkSrc ? new RegExp(linkSrc, 'i') : null;
    const skip = { SCRIPT: 1, STYLE: 1, NOSCRIPT: 1, TEMPLATE: 1 };
    const heads = [];
    for (const r of roots()) {
      for (const el of r.querySelectorAll('*')) {
        if (skip[el.tagName]) continue;
        let own = '';
        for (const n of el.childNodes) if (n.nodeType === 3) own += n.nodeValue;
        own = own.trim();
        if (!own) {
          const role = el.getAttribute('role');
          if (el.tagName === 'SECTION' || role === 'region' || role === 'group' || role === 'list') {
            own = (el.getAttribute('aria-label') || '').trim();
          }
        }
        if (own && own.length <= 80 && re.test(own) && !el.closest('nav')) heads.push(el);
      }
    }
    const big = (c) => { const r = c.getBoundingClientRect(); return r.width >= 60 && r.height >= 60; };
    for (const head of heads) {
      let anc = head.getAttribute('aria-label') ? head : head.parentElement;
      for (let depth = 0; anc && depth < 8; anc = anc.parentElement, depth++) {
        let cands = [...anc.querySelectorAll('a[href]')];
        if (linkRe) cands = cands.filter((c) => linkRe.test(c.getAttribute('href') || ''));
        else if (!cands.some(big)) cands = [...anc.querySelectorAll('[role=link],[role=button],button')];
        const tile = cands.find((c) =>
          !c.contains(head) && (anc === head || (head.compareDocumentPosition(c) & 4)) && big(c) && visible(c));
        if (tile) {
          tile.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' });
          return Object.assign(center(tile), { heads: heads.length });
        }
      }
    }
    const el = document.scrollingElement || document.documentElement;
    if (el.scrollTop + innerHeight >= el.scrollHeight - 4) {
      h.atBottom = (h.atBottom || 0) + 1;
      if (h.atBottom >= 5) { h.atBottom = 0; scrollTo(0, 0); }
    } else { h.atBottom = 0; scrollBy(0, innerHeight * 0.9); }
    return none({ heads: heads.length });
  };

  // First visible button/link whose label matches.
  h.text = (src) => {
    if (!src) return none();
    const re = new RegExp(src, 'i');
    const els = h.all('button,a,[role=button],[role=link],[role=menuitem],input[type=button],input[type=submit]');
    for (const el of els) {
      const a = (el.innerText || el.value || '').trim();
      const b = (el.getAttribute('aria-label') || '').trim();
      if (((a && a.length <= 60 && re.test(a)) || (b && b.length <= 60 && re.test(b))) && visible(el)) {
        return center(el);
      }
    }
    return none();
  };

  // The names on a "Who's watching?" screen, so the phone can ask which one.
  h.profiles = () => {
    const gate = /who.?s watching|quem est[áa] assistindo|quem vai assistir|qui regarde|qui est.ce|qui[ée]n (est[áa] viendo|ve)|wer schaut|chi (sta guardando|guarda)|(choose|select|pick) (a |your )?profile|escolh[ae] (um |o |seu )?perfil|choisi(r|ssez) (un |votre )?profil|elige (un |tu )?perfil/i;
    const heads = h.all('h1,h2,h3,[role=heading]').filter((el) => visible(el) && gate.test(el.innerText || ''));
    if (!heads.length) return [];
    const skip = /^(\+|add|new|manage|edit|done|ajouter|g[ée]rer|modifier|adicionar|gerenciar|editar|a[ñn]adir|administrar|hinzuf|verwalten|aggiungi|gestisci|sign out|sair|log ?out)|profil(e|es|s|o|i)?$/i;
    const names = [];
    for (const el of h.all('a,button,[role=button],[role=link],[role=option],li,[tabindex]')) {
      const t = (el.innerText || el.getAttribute('aria-label') || '').trim();
      if (!t || t.length > 24 || t.includes('\n') || skip.test(t) || gate.test(t) || !visible(el)) continue;
      if (!names.includes(t)) names.push(t);
      if (names.length >= 8) break;
    }
    return names;
  };

  // A profile tile on a "Who's watching?" screen: the clickable thing whose
  // short label contains the name. The closest (shortest) label wins.
  h.profile = (name) => {
    const n = (name || '').trim().toLowerCase();
    if (!n) return none();
    let best = null, bestLen = 1e9;
    const consider = (el, t, slack) => {
      t = (t || '').trim();
      if (t && t.length <= n.length + slack && t.toLowerCase().includes(n) && t.length < bestLen && visible(el)) { best = el; bestLen = t.length; }
    };
    for (const el of h.all('button,a,[role=button],[role=link],[role=option],[role=listitem],li,[tabindex]')) {
      consider(el, el.innerText, 24);
      consider(el, el.getAttribute('aria-label'), 24);
    }
    if (!best) {
      for (const el of h.all('*')) {
        let own = '';
        for (const c of el.childNodes) if (c.nodeType === 3) own += c.nodeValue;
        consider(el, own, 12);
      }
    }
    return best ? center(best) : none();
  };

  // Is this a sign-in page? Used to explain why nothing started playing.
  h.login = () => {
    const ok = (e) => visible(e) && !e.disabled;
    if (/\/(login|log-in|signin|sign-in)(\/|$)/i.test(location.pathname)) return true;
    return h.all('input[type=password],input[type=email],input[autocomplete~=username],input[name*=userLogin i]').some(ok);
  };

  // A pointer drawn on the page, for the phone's mouse mode. It fades when
  // left alone. (Built node by node: some sites forbid innerHTML.)
  h.cursor = (x, y) => {
    let c = document.getElementById('__hcur');
    if (!c) {
      const NS = 'http://www.w3.org/2000/svg';
      c = document.createElement('div'); c.id = '__hcur';
      c.style.cssText = 'position:fixed;left:0;top:0;width:30px;height:30px;z-index:2147483647;pointer-events:none;transition:opacity .4s;will-change:transform;filter:drop-shadow(0 1px 3px rgba(0,0,0,.6))';
      const svg = document.createElementNS(NS, 'svg'); svg.setAttribute('viewBox', '0 0 24 24'); svg.setAttribute('width', '30'); svg.setAttribute('height', '30');
      const path = document.createElementNS(NS, 'path');
      path.setAttribute('d', 'M4 2l15 9-6.500 1.500L16 20l-3 1.500-3.500-7.500L4 18z');
      path.setAttribute('fill', '#fff'); path.setAttribute('stroke', '#000'); path.setAttribute('stroke-width', '1.500'); path.setAttribute('stroke-linejoin', 'round');
      svg.appendChild(path); c.appendChild(svg);
      (document.fullscreenElement || document.documentElement).appendChild(c);
    }
    const home = document.fullscreenElement || document.documentElement;
    if (c.parentNode !== home) home.appendChild(c);
    c.style.transform = 'translate(' + (x - 5) + 'px,' + (y - 3) + 'px)';
    c.style.opacity = '1';
    clearTimeout(h.curT); h.curT = setTimeout(() => { c.style.opacity = '0'; }, 5000);
    return true;
  };

  // Full screen, asked for outright instead of pressing a site's own key
  // (which is a toggle, needs the player focused, and so works only sometimes).
  // What goes full screen is the player with everything drawn over it
  // (subtitles, controls): the whole page when the player already fills it,
  // otherwise the biggest box that is the same size as the video.
  h.isFull = () => !!document.fullscreenElement || !!document.querySelector('[data-hfill]') || matchMedia('(display-mode: fullscreen)').matches;
  // Chrome only lets a page go full screen right after someone touched the
  // PC itself, so there is a second way that needs no permission: Hammock
  // puts the whole window in full screen and stretches the player over the
  // page. fill() is the stretching.
  h.fill = (on) => {
    for (const old of document.querySelectorAll('[data-hfill]')) {
      old.setAttribute('style', old.dataset.hfill); if (!old.dataset.hfill) old.removeAttribute('style');
      old.removeAttribute('data-hfill');
    }
    const css = document.getElementById('__hfill'); if (css) css.remove();
    if (!on) return true;
    const t = h.fullTarget();
    if (t === document.documentElement) return true; // the player already fills the page
    t.dataset.hfill = t.getAttribute('style') || '';
    for (const [k, v] of Object.entries({ position: 'fixed', left: '0', top: '0', right: 'auto', bottom: 'auto', width: '100vw', height: '100vh', 'max-width': 'none', 'max-height': 'none', margin: '0', padding: '0', 'z-index': '2147483646', background: '#000', transform: 'none' })) t.style.setProperty(k, v, 'important');
    const st = document.createElement('style'); st.id = '__hfill';
    st.textContent = 'html{overflow:hidden!important}[data-hfill] video,video[data-hfill],iframe[data-hfill],[data-hfill] iframe{width:100%!important;height:100%!important;max-width:none!important;max-height:none!important;object-fit:contain!important}';
    document.documentElement.appendChild(st);
    return true;
  };
  h.fullTarget = () => {
    const vw = innerWidth, vh = innerHeight;
    const fills = (r) => r.width >= vw * 0.85 && r.height >= vh * 0.8;
    let el = h.video && h.video();
    if (!el) {
      // the player may live in a frame from another site
      let best = null, area = 0;
      for (const f of document.querySelectorAll('iframe')) {
        const r = f.getBoundingClientRect(), a = r.width * r.height;
        if (a > area && r.width > 200 && r.height > 120) { best = f; area = a; }
      }
      if (!best || area < vw * vh * 0.15) return document.documentElement;
      el = best;
    }
    const r0 = el.getBoundingClientRect();
    if (fills(r0)) return document.documentElement;
    let top = el;
    for (let p = el.parentElement; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
      const r = p.getBoundingClientRect();
      if (Math.abs(r.width - r0.width) > Math.max(6, r0.width * 0.03) || Math.abs(r.height - r0.height) > Math.max(6, r0.height * 0.03)) break;
      top = p;
    }
    return top;
  };
  h.full = (on) => {
    if (!on) { if (document.fullscreenElement) document.exitFullscreen().catch(() => {}); return true; }
    if (document.fullscreenElement) return true;
    const t = h.fullTarget();
    return t.requestFullscreen({ navigationUI: 'hide' }).then(() => true, (e1) => document.documentElement.requestFullscreen().then(() => true, () => false));
  };

  h.css = (sel) => {
    const el = h.all(sel).find(visible);
    return el ? center(el) : none();
  };

  window.__h = h;
})();
