// voice.js: reading aloud and dictation on rota's pages: the app, the review pages, the reports.
// ElevenLabs does both through rota when its key may (rota keeps the key and asks it); else the
// browser's own voice and dictation do. Every field you write in gets a microphone while you
// write in it; anything you select gets a "Read aloud" button; the app's messages have a
// speaker of their own (rotaVoice.say).
(function () {
  'use strict';
  if (window.rotaVoice) return;
  const me = document.currentScript;
  let tok = (me && me.dataset.token) || '';
  const token = () => tok || (document.body && document.body.dataset.token) || '';
  // ask posts to rota with the pages' token. rota makes a new one each time it restarts, as it does
  // when a new one is installed, and a page open since then fetches it and asks again.
  async function ask(path, body, signal) {
    const go = () => fetch(path, {method: 'POST', headers: {'X-Rota-Token': token()}, body, signal});
    let r = await go();
    if (r.status === 403) {
      const m = /data-token="([0-9a-f]+)"/.exec(await (await fetch('/', {cache: 'no-store'})).text());
      if (m) { tok = m[1]; r = await go(); }
    }
    return r;
  }
  // fell says why the browser's own voice or dictation was used where ElevenLabs could be, on the
  // page and in rota's log: a phone shows no console.
  function fell(why) {
    note(why);
    ask('/api/voice/fell', new URLSearchParams({why})).catch(() => {});
  }
  const SR = window.SpeechRecognition || window.webkitSpeechRecognition;
  const canRecord = !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia && window.MediaRecorder);
  // synth is the browser's voice the page reads with, W's: the top page's when this page is a frame
  // in another of rota's pages, as the review page's chat is. Safari tells only the page in a tab
  // that last opened its own speechSynthesis when a part starts and ends, and speaks a reading's next
  // part only once told the part before ended: the review page, whose chat opened its own after it,
  // read the first part of a reading and no more, its Pause and Stop showing for good. The tab's one
  // is told of them all.
  const W = (() => { try { if (window.top !== window && 'speechSynthesis' in window.top) return window.top; } catch (e) { /* another site's page */ } return window; })();
  const canSpeak = 'speechSynthesis' in W;
  const synth = canSpeak ? W.speechSynthesis : null;
  const MOST = 20000; // the most one reading reads: a whole page selected is not read to the end
  const V = {known: false, key: false, say: false, listen: false, sayWhy: '', listenWhy: '', max: 5000, voice: '', speed: 1};
  // DEV is what this device keeps for itself: the browser's voice it reads with (its voiceURI; ''
  // its default), as each device has its own, and how loud it reads, 0 to 1.
  // say and listen: who reads aloud and who takes dictation on it, 'eleven' (ElevenLabs, when it
  // can) or 'device' (its own), whatever rota may.
  const DEV = {voice: '', volume: 1, say: 'eleven', listen: 'eleven'};
  try { Object.assign(DEV, JSON.parse(localStorage.getItem('rota.voice') || '{}')); } catch (e) { /* a private window: the defaults */ }
  function setDevice(patch) {
    Object.assign(DEV, patch);
    DEV.volume = Math.min(1, Math.max(0, Number(DEV.volume) || 0));
    try { localStorage.setItem('rota.voice', JSON.stringify(DEV)); } catch (e) { /* kept until the page closes */ }
    changed();
  }
  // browserVoices are this device's own voices, its default first; they come a moment after the
  // page opens.
  function browserVoices() {
    return voicesNow().map(v => ({uri: v.voiceURI, name: v.name, lang: v.lang, isDefault: v.default}));
  }
  function canSpeakNow() { return canSpeak; }
  // voicesNow are this device's voices, as it last listed them: an iPhone or iPad may list none
  // for a moment, and its voice chosen would then not be found.
  let voicesSeen = [];
  function voicesNow() {
    if (!canSpeakNow()) return [];
    const v = synth.getVoices();
    if (v.length) voicesSeen = v;
    return voicesSeen;
  }
  if (canSpeakNow()) try { synth.addEventListener('voiceschanged', () => { voicesNow(); changed(); }); } catch (e) { /* an older browser: the list as it is */ }
  // voiceList is the ElevenLabs voices to choose from, as rota lists them, asked once.
  let voicesAsked = null;
  function voiceList(again) {
    if (!voicesAsked || again) voicesAsked = fetch('/api/voice/voices', {cache: 'no-store'}).then(r => r.ok ? r.json() : {voices: []}).catch(() => ({voices: []}));
    return voicesAsked;
  }

  // ---- what rota found the key may do ----
  let asking = null;
  function look() {
    asking = fetch('/api/voice', {cache: 'no-store'}).then(r => r.ok ? r.json() : null).then(j => {
      if (j) Object.assign(V, j, {known: true});
      changed();
    }).catch(() => {});
    return asking;
  }
  function changed() { document.dispatchEvent(new CustomEvent('rotavoice')); placeMic(); }
  const elevenSays = () => V.say && DEV.say !== 'device';
  const elevenListens = () => V.listen && canRecord && DEV.listen !== 'device';
  const canListen = () => window.isSecureContext !== false && (elevenListens() || !!SR); // a microphone needs https or this machine
  document.addEventListener('visibilitychange', () => { if (!document.hidden) look(); }); // a key set elsewhere meanwhile

  // ---- the pieces on the page ----
  const svg = d => `<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${d}</svg>`;
  const ICON = {
    mic: svg('<rect x="9" y="2" width="6" height="12" rx="3"/><path d="M5 10v1a7 7 0 0 0 14 0v-1"/><line x1="12" y1="18" x2="12" y2="22"/>'),
    speaker: svg('<polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.5 8.5a5 5 0 0 1 0 7"/><path d="M19 5a10 10 0 0 1 0 14"/>'),
    stop: svg('<rect x="6" y="6" width="12" height="12" rx="2" fill="currentColor"/>'),
    pause: svg('<rect x="6" y="5" width="4" height="14" rx="1" fill="currentColor"/><rect x="14" y="5" width="4" height="14" rx="1" fill="currentColor"/>'),
    play: svg('<polygon points="7 5 19 12 7 19 7 5" fill="currentColor"/>'),
    wait: svg('<circle cx="12" cy="12" r="9" stroke-dasharray="14 42"/>'),
  };
  const style = document.createElement('style');
  style.textContent = `
.vmic{position:absolute;z-index:2147483000;width:28px;height:28px;border-radius:50%;border:0;margin:0;padding:0;display:none;align-items:center;justify-content:center;background:transparent;color:#6b6b78;cursor:pointer;-webkit-tap-highlight-color:transparent;touch-action:manipulation}
.vmic.show{display:flex}.vmic:hover{background:rgba(127,127,140,.16)}
.vmic.rec{background:#d93025;color:#fff;animation:vpulse 1.2s ease-in-out infinite}
.vmic.busy{cursor:progress}.vmic.busy svg{animation:vspin 1s linear infinite}
.vmic-pad{padding-right:34px!important}.vmic-host{position:relative}.vmic.vmic-corner{position:fixed}
.vpill,.vplay,.vnote{position:fixed;z-index:2147483001;display:none;align-items:center;gap:6px;border:0;margin:0;border-radius:999px;padding:8px 13px;font:600 13px/1.2 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;background:#1b1b1f;color:#fff;box-shadow:0 4px 16px rgba(0,0,0,.28);cursor:pointer;-webkit-tap-highlight-color:transparent;touch-action:manipulation;white-space:nowrap}
.vpill.show,.vplay.show,.vnote.show{display:flex}
.vplay{padding:0;gap:0;cursor:default} /* one pill: pause or play, then stop */
.vplay button{display:flex;align-items:center;gap:6px;border:0;margin:0;padding:8px 13px;background:none;color:inherit;font:inherit;cursor:pointer;-webkit-tap-highlight-color:transparent;touch-action:manipulation}
.vplay button+button{border-left:1px solid rgba(127,127,140,.45)}
.vpill,.vplay{left:50%;transform:translateX(-50%);bottom:calc(env(safe-area-inset-bottom,0px) + 92px)} /* one place, away from the menu a phone or tablet shows by the selection */
.vnote{left:50%;transform:translateX(-50%);top:calc(env(safe-area-inset-top,0px) + 12px);cursor:default;font-weight:500;white-space:normal;max-width:min(92vw,520px);border-radius:12px}
@media (prefers-color-scheme:dark){.vpill,.vplay,.vnote{background:#ececf1;color:#121216}.vmic{color:#a3a3ae}}
@keyframes vpulse{0%,100%{box-shadow:0 0 0 0 rgba(217,48,37,.5)}50%{box-shadow:0 0 0 7px rgba(217,48,37,0)}}
@keyframes vspin{to{transform:rotate(360deg)}}
.vsay.on{color:#d93025}`;
  const make = (cls, html, label) => {
    const b = document.createElement('button');
    b.type = 'button'; b.className = cls; b.innerHTML = html;
    if (label) { b.setAttribute('aria-label', label); b.title = label; }
    return b;
  };
  const mic = make('vmic', ICON.mic, 'Speak: what you say is written here');
  const pill = make('vpill', ICON.speaker + '<span>Read aloud</span>');
  // the player, while it reads: pause or play, and stop
  const player = document.createElement('div');
  player.className = 'vplay'; player.setAttribute('role', 'group'); player.setAttribute('aria-label', 'Reading aloud');
  const pauser = make('vpause', ICON.pause + '<span>Pause</span>');
  const stopper = make('vstop', ICON.stop + '<span>Stop</span>');
  player.append(pauser, stopper);
  function showPaused(paused) { pauser.innerHTML = paused ? ICON.play + '<span>Play</span>' : ICON.pause + '<span>Pause</span>'; keyed(pauser, paused ? 'Play' : 'Pause', 'p'); }
  // The keys press these buttons: p Read aloud, or Pause or Play while it reads, and x Stop. A page
  // whose own shortcut is one of them keeps it, and says so in its body's data-ownkeys. keyed names
  // a button's key in its tooltip, where the key is its.
  const owned = k => !!document.body && (document.body.dataset.ownkeys || '').split(' ').includes(k);
  function keyed(b, label, k) {
    b.title = owned(k) ? label : label + ' (' + k + ')';
    if (owned(k)) b.removeAttribute('aria-keyshortcuts'); else b.setAttribute('aria-keyshortcuts', k);
  }
  const noteEl = document.createElement('div');
  noteEl.className = 'vnote'; noteEl.setAttribute('role', 'status');
  let noteT = 0;
  function note(text) {
    noteEl.textContent = text; noteEl.classList.add('show');
    clearTimeout(noteT); noteT = setTimeout(() => noteEl.classList.remove('show'), 5000);
  }
  // A tap on these keeps the focus and the selection where they are: on a phone the keyboard
  // stays up and the selected words stay selected.
  for (const b of [mic, pill, pauser, stopper]) {
    b.addEventListener('pointerdown', e => e.preventDefault());
    b.addEventListener('mousedown', e => e.preventDefault());
  }
  function mount() {
    document.head.appendChild(style);
    for (const x of [mic, pill, player, noteEl]) document.body.appendChild(x);
    keyed(pill, 'Read aloud', 'p'); keyed(pauser, 'Pause', 'p'); keyed(stopper, 'Stop', 'x');
  }
  if (document.body) mount(); else document.addEventListener('DOMContentLoaded', mount);

  // audioMode tells an iPhone or iPad what the page does with sound (Safari's Audio Session):
  // playback plays with the ringer off, but takes the microphone away, so dictation asks for
  // play-and-record, and each gives it back to auto when it is done.
  function audioMode(type) {
    try { if (navigator.audioSession && navigator.audioSession.type !== type) navigator.audioSession.type = type; } catch (e) { /* not this browser's */ }
  }

  // ---- reading aloud ----
  // ElevenLabs' audio plays through Web Audio, in a context each reading opens in its tap and
  // closes when it ends: a phone keeps a context it let play in a tap playing, where it may refuse
  // a player that starts once the audio has come. None is kept from one reading to the next: an
  // iPhone or iPad can keep a context running in silence once it outlived what it was opened for,
  // as the page told it the sound was over (audioMode auto), the page was away, or the sound went
  // to other speakers; it read nothing, and said nothing was wrong.
  let actx = null; // the reading's, or one opened for the next (prime)
  function opened() {
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return null;
    try {
      if (!rec) audioMode('playback'); // an iPhone or iPad plays it with its ringer off
      if (!actx || actx.state === 'closed') actx = new AC();
      if (actx.state !== 'running') actx.resume().catch(() => {});
      const s = actx.createBufferSource(); // a moment of silence in the tap: an older iPhone opens it only for a sound
      s.buffer = actx.createBuffer(1, 1, 22050);
      s.connect(actx.destination);
      s.start(0);
    } catch (e) { return null; }
    return actx;
  }

  // parts cuts text where a reader pauses, each part at most as long as limits says, the last limit
  // for every part after: a short first part starts soon, and each next one is made while the one
  // before plays.
  function parts(text, limits) {
    const out = [];
    let left = text, lim = limits[0];
    while (left) {
      if (left.length <= lim) { out.push(left); break; }
      let cut = -1;
      for (const re of [/\n/g, /[.!?…](?=\s)/g, /[,;:](?=\s)/g, / /g]) {
        let m, at = -1;
        re.lastIndex = 0;
        while ((m = re.exec(left)) && m.index < lim) at = m.index + 1;
        if (at > lim / 3) { cut = at; break; }
      }
      if (cut < 1) cut = lim;
      out.push(left.slice(0, cut).trim());
      left = left.slice(cut).trim();
      lim = limits[Math.min(out.length, limits.length - 1)];
    }
    return out.filter(Boolean);
  }
  function clean(text) {
    return String(text || '').replace(/\r/g, '').replace(/[ \t ]+/g, ' ').replace(/ *\n[\n ]*/g, '\n').trim();
  }

  let reading = null; // {stopped, btn, cancel}
  // say reads text aloud: as this device chose, ElevenLabs when it may, else its own voice; use
  // 'eleven' or 'browser' reads with that one whatever this device chose (a sample in Settings).
  function say(text, btn, use) {
    const browser = use === 'browser' || use !== 'eleven' && !elevenSays();
    if (reading && btn && reading.btn === btn) { stop(); return; } // its button again: stop
    stop();
    text = clean(text);
    if (!text) return;
    if (text.length > MOST) { text = text.slice(0, MOST); note('Reads the first ' + MOST.toLocaleString() + ' characters'); }
    const run = {stopped: false, btn, cancel: null, ctl: window.AbortController ? new AbortController() : null};
    reading = run;
    if (btn) btn.classList.add('on');
    pill.classList.remove('show');
    showPaused(false);
    player.classList.add('show');
    if (!browser && V.say && (run.ctx = opened())) readEleven(run, parts(text, sizes()));
    else {
      if (use || DEV.say === 'device') { /* asked for */ } else if (V.key && (V.say || !V.known)) fell(V.known ? 'This browser cannot play the audio ElevenLabs reads: the browser reads it' : 'rota had not said yet whether ElevenLabs reads: the browser reads it');
      else if (V.key && V.sayWhy) note(V.sayWhy + ': the browser reads it');
      readBrowser(run, text);
    }
  }
  // pause pauses a reading, or plays it on from where it paused: ElevenLabs's audio by stopping
  // the clock of what plays it, the browser's voice as it pauses itself.
  function pause() {
    const run = reading;
    if (!run) return;
    run.paused = !run.paused;
    if (run.kind === 'browser') { if (run.paused) synth.pause(); else synth.resume(); }
    else if (run.ctx) { if (run.paused) run.ctx.suspend().catch(() => {}); else run.ctx.resume().catch(() => {}); }
    if (!run.paused && run.wake) run.wake();
    showPaused(run.paused);
  }
  // unpaused waits while the reading is paused: between two parts, the next waits for Play.
  async function unpaused(run) {
    while (run.paused && !run.stopped) await new Promise(r => { run.wake = r; });
  }
  function stop() {
    const run = reading;
    if (!run) return;
    if (run.paused) { // what was paused plays no more, and whatever reads next is not paused
      if (run.kind === 'browser') synth.resume(); else if (run.ctx) run.ctx.resume().catch(() => {});
    }
    run.stopped = true;
    if (run.wake) run.wake();
    if (run.cancel) run.cancel();
    if (run.ctl) run.ctl.abort(); // the parts asked for ahead
    done(run);
  }
  function done(run) {
    if (reading !== run) return;
    reading = null;
    if (run.ctx) { // its sound is over: the next reading opens its own
      if (actx === run.ctx) actx = null;
      run.ctx.close().catch(() => {});
    }
    if (!rec && !busy) audioMode('auto');
    if (run.btn) run.btn.classList.remove('on');
    player.classList.remove('show');
    placePill();
  }
  function fetchPart(text, run) {
    const p = ask('/api/voice/say', new URLSearchParams({text}), run.ctl ? run.ctl.signal : undefined).then(async r => {
      if (r.ok) return r.arrayBuffer();
      const j = await r.json().catch(() => ({}));
      throw new Error(r.status === 403 ? 'rota refused the page: reload it' : j.error || 'ElevenLabs did not read it');
    });
    p.catch(() => {}); // a part fetched ahead and not played, as the reading stopped
    return p;
  }
  async function readEleven(run, ps) {
    run.kind = 'eleven';
    // the parts asked for ahead, two at a time: read fast, a part plays quicker than ElevenLabs
    // makes the next one
    const ahead = [];
    let asked = 0;
    const more = () => { while (ahead.length < 2 && asked < ps.length) ahead.push(fetchPart(ps[asked++], run)); };
    more();
    for (let i = 0; i < ps.length; i++) {
      let bytes;
      try { bytes = await ahead.shift(); } catch (e) {
        if (run.stopped) return;
        fell(e.message + (canSpeak ? ': the browser reads it' : ''));
        look();
        readBrowser(run, ps.slice(i).join('\n'));
        return;
      }
      if (run.stopped) return;
      more();
      const why = await play(bytes, run);
      if (run.stopped) return;
      if (why) { fell(why + (canSpeak ? ': the browser reads it' : '')); if (canSpeak) readBrowser(run, ps.slice(i).join('\n')); else done(run); return; }
    }
    done(run);
  }
  // speed is how fast the voice reads, 1 to 3 (voice_speed).
  const speed = () => Math.min(3, Math.max(1, Number(V.speed) || 1));
  // sizes are how long the parts of an ElevenLabs reading are: the first short, so it starts soon,
  // the next ones made while those before play, two at a time, so even read at 3x none waits. They
  // are the same at every speed, so what rota keeps of a reading serves every speed.
  function sizes() {
    const grow = 1.25, out = [160];
    while (out.length < 12 && out[out.length - 1] < 1200) out.push(Math.min(1200, Math.round(out[out.length - 1] * grow)));
    return out.map(x => Math.min(x, V.max || 1200));
  }
  // stretched is the audio at the speed chosen, its pitch kept: SoundTouch's time stretch
  // (soundtouch.js, LGPL), loaded the first time it is needed.
  let soundTouch = null;
  async function stretched(buffer, ctx) {
    const sp = speed();
    if (Math.abs(sp - 1) < 0.01) return buffer;
    const ST = await (soundTouch = soundTouch || import('/soundtouch.js'));
    const st = new ST.SoundTouch();
    st.tempo = sp;
    const chans = [...Array(Math.min(2, buffer.numberOfChannels)).keys()].map(c => buffer.getChannelData(c));
    const L = chans[0], R = chans[1] || L, rate = buffer.sampleRate;
    // silence after it: SoundTouch keeps back the last 16,384 frames it was given
    const total = L.length + 16384 + Math.round(rate * 0.25);
    const source = {extract(t, n, pos) {
      let i = 0;
      for (; i < n && pos + i < total; i++) { const k = pos + i; t[2 * i] = k < L.length ? L[k] : 0; t[2 * i + 1] = k < R.length ? R[k] : 0; }
      return i;
    }};
    const filter = new ST.SimpleFilter(source, st), chunk = new Float32Array(8192 * 2), got = [];
    let n, frames = 0;
    while ((n = filter.extract(chunk, 8192)) > 0) { got.push(chunk.slice(0, n * 2)); frames += n; }
    const want = Math.min(frames, Math.ceil(L.length / sp) + Math.round(rate * 0.05)); // without the silence
    const out = ctx.createBuffer(chans.length, want, rate), left = out.getChannelData(0), right = chans.length > 1 ? out.getChannelData(1) : null;
    let at = 0;
    for (const c of got) {
      for (let i = 0; i < c.length / 2 && at < want; i++, at++) { left[at] = c[2 * i]; if (right) right[at] = c[2 * i + 1]; }
    }
    return out;
  }
  // play plays one part, and says why not when it cannot ('' when it played).
  async function play(bytes, run) {
    const ctx = run.ctx;
    let buffer;
    try { buffer = await new Promise((res, rej) => ctx.decodeAudioData(bytes, res, rej)); } catch (e) {
      return run.stopped ? '' : 'This browser could not open the audio ElevenLabs read';
    }
    if (run.stopped) return '';
    try { buffer = await stretched(buffer, ctx); } catch (e) { /* at its own speed */ }
    await unpaused(run);
    if (run.stopped) return '';
    if (ctx.state !== 'running') try { await ctx.resume(); } catch (e) { /* said below */ }
    if (ctx.state !== 'running') return 'This browser did not let the page play sound (' + ctx.state + ')';
    return new Promise(res => {
      const src = ctx.createBufferSource();
      src.buffer = buffer;
      const loud = ctx.createGain(); // this device's volume
      loud.gain.value = DEV.volume;
      src.connect(loud);
      loud.connect(ctx.destination);
      src.onended = () => res('');
      run.cancel = () => { try { src.stop(); } catch (e) { /* ended */ } res(''); };
      src.start();
    });
  }
  // readBrowser reads with this device's own voice. It gives the browser every part at once, in
  // the tap, and the browser reads them one after another: an iPhone or iPad speaks what a tap gave
  // it, and need not say when a part ended, so a reading that waited for that to give the next part
  // stopped after its first sentence. The parts are kept until read, as a browser may forget one no
  // one holds; and the reading ends once the browser reads nothing more, said or not.
  function readBrowser(run, text) {
    run.kind = 'browser';
    if (!canSpeak) { note('This browser cannot read aloud'); done(run); return; }
    const mine = DEV.voice && voicesNow().find(v => v.voiceURI === DEV.voice);
    let left = 0, started = false;
    const ended = () => { if (--left <= 0 && reading === run && !run.stopped) done(run); };
    run.parts = parts(text, [200]).map(p => { // a browser stops a long utterance midway
      const u = new W.SpeechSynthesisUtterance(p);
      if (mine) { u.voice = mine; u.lang = mine.lang; }
      u.rate = speed();
      u.volume = DEV.volume;
      u.onstart = () => { started = true; };
      u.onend = ended;
      u.onerror = ended;
      return u;
    });
    left = run.parts.length;
    run.cancel = () => synth.cancel();
    if (synth.speaking || synth.pending) synth.cancel();
    for (const u of run.parts) synth.speak(u);
    const from = Date.now();
    const watch = setInterval(() => {
      if (reading !== run || run.stopped) { clearInterval(watch); return; }
      if (run.paused || synth.speaking || synth.pending) return;
      if (started) { clearInterval(watch); done(run); return; } // read to the end, unsaid
      if (Date.now() - from < 3000) return;
      clearInterval(watch); // a phone may drop it without a word: Stop reading does not stay
      done(run);
      note('The browser did not read it: tap again to read it');
    }, 500);
  }
  stopper.addEventListener('click', e => { e.preventDefault(); e.stopPropagation(); stop(); });
  if (W !== window) addEventListener('pagehide', () => stop()); // a frame's reading, in its top page's voice, goes with the frame
  pauser.addEventListener('click', e => { e.preventDefault(); e.stopPropagation(); pause(); });

  // ---- read what is selected ----
  const FIELD_TYPES = ['', 'text', 'search', 'url', 'email'];
  const isField = x => !!x && (x.tagName === 'TEXTAREA' || x.tagName === 'INPUT' && FIELD_TYPES.includes((x.getAttribute('type') || '').toLowerCase()));
  function selection() { // the words selected, in a field or on the page
    const a = document.activeElement;
    if (isField(a) && a.selectionEnd > a.selectionStart) return {text: a.value.slice(a.selectionStart, a.selectionEnd)};
    const s = window.getSelection();
    if (!s || s.isCollapsed) return null;
    const text = s.toString();
    return text.trim() ? {text} : null;
  }
  // the note selected, which reads when no words are: its text, as the page says with
  // rotaVoice.note (the review page's note the cursor is on), or '' for none
  let noteSaid = '';
  const noteText = () => noteSaid.trim();
  // placePill shows Read aloud while words or a note are selected, always in one place, where Stop
  // reading shows while it reads: by the selection, it would cover the menu an iPhone or iPad shows
  // there, above or below the words as room allows.
  let shown = '', selT = 0;
  function placePill() {
    const text = (selection() || {}).text || noteText();
    if (!text) { pill.classList.remove('show'); shown = ''; return; }
    shown = text;
    pill.classList.toggle('show', !reading);
  }
  document.addEventListener('selectionchange', () => { clearTimeout(selT); selT = setTimeout(placePill, 180); });
  pill.addEventListener('click', e => {
    e.preventDefault(); e.stopPropagation();
    const text = shown || (selection() || {}).text || noteText();
    pill.classList.remove('show');
    say(text);
  });
  // the keys, as the buttons showing: not while the person types, nor a key the page took
  const typing = x => !!x && (x.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(x.tagName));
  addEventListener('keydown', e => {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.repeat || typing(e.target) || owned(e.key)) return;
    if (e.key === 'p' && !reading) placePill(); // what was selected a moment ago
    const b = e.key === 'p' ? (reading ? pauser : pill.classList.contains('show') && pill) : e.key === 'x' && reading && stopper;
    if (!b) return;
    e.preventDefault();
    b.click();
  });

  // ---- dictation ----
  let field = null, rec = null, busy = false;
  let writing = null; // while what was said is written down: the field it was said for, as rec has it
  const writable = x => isField(x) && !x.disabled && !x.readOnly && x.type !== 'password' && !x.hasAttribute('data-nomic'); // data-nomic: a number, say
  // drawn is the field the page shows for f: f, or the one it drew in its place, which has its id,
  // while the page shows the same place; another thread's reply box has the same id.
  const drawn = (f, href) => f && !f.isConnected && f.id && location.href === href ? document.getElementById(f.id) || f : f;
  // placeMic puts the microphone in the field written in. While it records or writes down, it
  // stays on the screen whatever the page draws, so a tap always stops it.
  // The microphone sits in the field's own box, just after the field, so it moves with the field
  // whatever scrolls: the page, a list, or a phone's view with its keyboard up. The field's box
  // holds it (vmic-host) while it is there; once hidden, it leaves the page's boxes.
  let host = null;
  function unhost() {
    if (host) host.classList.remove('vmic-host');
    host = null;
  }
  function placeMic() {
    const t = rec || writing; // recording or writing down, it stays with the field it was for
    const f = t ? (t.field = drawn(t.field, t.href)) : field;
    const on = !!f && f.isConnected && !!f.parentElement && f.offsetWidth > 0 && f.offsetHeight > 0;
    const show = canListen() && (rec || busy || on && document.activeElement === f);
    document.querySelectorAll('.vmic-pad').forEach(x => { if (x !== f || !show) x.classList.remove('vmic-pad'); });
    if (!show || !on && !rec && !busy) {
      mic.classList.remove('show');
      unhost();
      if (mic.parentNode !== document.body && document.body) document.body.appendChild(mic);
      return;
    }
    mic.classList.add('show');
    if (!on) { // the field is gone while it records: the microphone waits at the corner, to stop it
      unhost();
      if (mic.parentNode !== document.body) document.body.appendChild(mic);
      mic.classList.add('vmic-corner');
      mic.style.left = (innerWidth - 44) + 'px'; mic.style.top = (innerHeight - 120) + 'px';
      return;
    }
    mic.classList.remove('vmic-corner');
    const box = f.parentElement;
    if (host !== box) {
      unhost();
      if (getComputedStyle(box).position === 'static') { box.classList.add('vmic-host'); host = box; }
    }
    if (mic.parentNode !== box || mic.previousSibling !== f) box.insertBefore(mic, f.nextSibling);
    f.classList.add('vmic-pad');
    // the field's place in the box both are placed in (its offsetParent, which holds the
    // microphone as well)
    const tall = f.tagName === 'TEXTAREA' && f.offsetHeight > 44;
    mic.style.left = (f.offsetLeft + f.offsetWidth - 32) + 'px';
    mic.style.top = (tall ? f.offsetTop + f.offsetHeight - 32 : f.offsetTop + (f.offsetHeight - 28) / 2) + 'px';
  }
  let rafT = 0;
  const soon = () => { if (!rafT) rafT = requestAnimationFrame(() => { rafT = 0; placeMic(); if (pill.classList.contains('show')) placePill(); }); };
  document.addEventListener('focusin', e => { if (writable(e.target)) field = e.target; soon(); }, true);
  document.addEventListener('focusout', () => setTimeout(soon, 0), true);
  document.addEventListener('input', soon, true);
  addEventListener('scroll', soon, true);
  addEventListener('resize', soon);
  if (window.visualViewport) { visualViewport.addEventListener('resize', soon); visualViewport.addEventListener('scroll', soon); }
  setInterval(() => { if (rec || busy) soon(); }, 400); // while it records, the page may draw the field again

  function setMic(state) {
    mic.classList.toggle('rec', state === 'rec');
    mic.classList.toggle('busy', state === 'busy');
    mic.innerHTML = state === 'rec' ? ICON.stop : state === 'busy' ? ICON.wait : ICON.mic;
    const label = state === 'rec' ? 'Stop: write down what you said' : state === 'busy' ? 'Writing it down…' : 'Speak: what you say is written here';
    mic.setAttribute('aria-label', label); mic.title = label;
    soon();
  }
  mic.addEventListener('click', e => {
    e.preventDefault(); e.stopPropagation();
    if (rec) { rec.stop(); return; } // recording, or opening the microphone
    if (busy) return; // writing it down
    if (field && field.isConnected) listen(field);
  });
  addEventListener('keydown', e => { if (e.key === 'Escape' && rec) { e.preventDefault(); e.stopPropagation(); rec.stop(); } }, true); // only the recording stops

  function listen(f) {
    if (elevenListens()) record(f); else if (SR) recognize(f);
  }
  async function record(f) {
    const at = {field: f, href: location.href}; // where what is said goes
    const session = {field: f, href: at.href, stop() { this.cancelled = true; rec = null; busy = false; setMic(''); }};
    rec = session; busy = true; setMic('busy'); // a second tap while the microphone opens stops it
    if (reading) stop(); // it would hear itself
    audioMode('play-and-record');
    let stream;
    try { stream = await navigator.mediaDevices.getUserMedia({audio: true}); } catch (e) {
      if (rec === session) { rec = null; busy = false; setMic(''); }
      audioMode('auto');
      note('No microphone: ' + (e.name === 'NotAllowedError' ? 'the browser was not allowed to use it' : e.message || e.name));
      return;
    }
    if (session.cancelled || rec !== session) { stream.getTracks().forEach(t => t.stop()); audioMode('auto'); return; }
    busy = false;
    const type = ['audio/webm;codecs=opus', 'audio/webm', 'audio/mp4', 'audio/ogg;codecs=opus'].find(t => MediaRecorder.isTypeSupported && MediaRecorder.isTypeSupported(t)) || '';
    let mr;
    try { mr = new MediaRecorder(stream, type ? {mimeType: type} : undefined); } catch (e) {
      stream.getTracks().forEach(t => t.stop());
      audioMode('auto');
      rec = null; setMic('');
      note('This browser cannot record: ' + e.message);
      return;
    }
    const chunks = [];
    mr.ondataavailable = e => { if (e.data && e.data.size) chunks.push(e.data); };
    mr.onstop = async () => {
      stream.getTracks().forEach(t => t.stop());
      audioMode('auto');
      clearTimeout(rec && rec.limit);
      rec = null; busy = true; writing = at; setMic('busy');
      const blob = new Blob(chunks, {type: mr.mimeType || type || 'audio/webm'});
      const ext = /mp4|aac|m4a/.test(blob.type) ? 'm4a' : /ogg/.test(blob.type) ? 'ogg' : 'webm';
      const body = new FormData();
      body.append('audio', blob, 'speech.' + ext);
      try {
        const r = await ask('/api/voice/listen', body);
        const j = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(r.status === 403 ? 'rota restarted: reload the page' : j.error || 'ElevenLabs did not write it down');
        if (j.text) put(at, j.text); else note('Nothing was heard');
      } catch (e) {
        await look();
        fell(e.message + (!elevenListens() && SR ? '. Tap the microphone again: the browser listens now.' : ''));
      }
      busy = false; writing = null; setMic('');
    };
    mr.start(1000);
    rec = {field: f, href: at.href, stop: () => { if (mr.state !== 'inactive') mr.stop(); }, limit: setTimeout(() => { if (mr.state !== 'inactive') mr.stop(); }, 5 * 60e3)};
    setMic('rec');
  }
  function recognize(f) {
    const at = {field: f, href: location.href};
    const r = new SR();
    r.continuous = true; r.interimResults = false;
    r.lang = navigator.language || 'en-US';
    let limit = 0;
    r.onresult = e => {
      for (let i = e.resultIndex; i < e.results.length; i++) if (e.results[i].isFinal) put(at, e.results[i][0].transcript.trim());
    };
    r.onerror = e => { if (e.error !== 'no-speech' && e.error !== 'aborted') note('Dictation stopped: ' + (e.error === 'not-allowed' ? 'the browser was not allowed to use the microphone' : e.error)); };
    r.onend = () => { clearTimeout(limit); audioMode('auto'); if (rec && rec.r === r) { rec = null; setMic(''); } };
    if (reading) stop();
    audioMode('play-and-record');
    try { r.start(); } catch (e) { audioMode('auto'); note('Dictation: ' + e.message); return; }
    rec = {field: f, href: at.href, r, stop: () => r.stop()};
    limit = setTimeout(() => { try { r.abort(); } catch (e) { /* ended */ } if (rec && rec.r === r) { rec = null; setMic(''); } }, 5 * 60e3); // a browser that stops telling
    setMic('rec');
  }
  // put writes what was said into the field it was said for, where its cursor is, as if typed:
  // the page saves a draft, grows the box and so on, as it does for what is typed. A field the page
  // drew again is the same one only while the page shows the same place: another thread's reply
  // box has the same id.
  function put(at, text) {
    if (!text) return;
    const f = drawn(at.field, at.href);
    if (!f.isConnected || f.disabled || f.readOnly) {
      if (navigator.clipboard) navigator.clipboard.writeText(text).catch(() => {});
      note('The field is gone; what you said is copied: ' + text);
      return;
    }
    const v = f.value;
    let a = v.length, b = v.length;
    try { if (f.selectionStart != null) { a = f.selectionStart; b = f.selectionEnd; } } catch (e) { /* an email field has no cursor */ }
    const before = v.slice(0, a), words = (before && !/\s$/.test(before) ? ' ' : '') + text;
    f.focus({preventScroll: true});
    let done = false;
    try { f.setSelectionRange(a, b); done = document.execCommand('insertText', false, words); } catch (e) { done = false; }
    if (!done || f.value === v) {
      f.value = v.slice(0, a) + words + v.slice(b);
      try { f.setSelectionRange(a + words.length, a + words.length); } catch (e) { /* no cursor */ }
      f.dispatchEvent(new Event('input', {bubbles: true}));
    }
    soon();
  }

  window.rotaVoice = {
    info: V,
    refresh: look,
    say,
    stop,
    reading: () => !!reading,
    pause,
    paused: () => !!(reading && reading.paused),
    // note tells the text of the note selected, or '' for none: Read aloud shows for it, and reads
    // it when no words are selected
    note: text => { noteSaid = String(text || ''); placePill(); },
    // prime opens what ElevenLabs's audio plays in, in a tap whose reading comes later, once rota
    // answered (a sample of a voice chosen): eleven, for ElevenLabs whatever this device chose
    prime: eleven => { if (eleven ? V.say : elevenSays()) opened(); },
    readsWith: () => elevenSays() ? 'ElevenLabs' : canSpeak ? 'browser' : '',
    listensWith: () => elevenListens() ? 'ElevenLabs' : SR ? 'browser' : '',
    // can says what could read and listen here, whatever this device chose
    can: () => ({elevenSay: !!V.say, elevenListen: !!(V.listen && canRecord), deviceSay: canSpeak, deviceListen: !!SR && window.isSecureContext !== false}),
    device: DEV,
    setDevice,
    browserVoices,
    voiceList,
  };
  look();
})();
