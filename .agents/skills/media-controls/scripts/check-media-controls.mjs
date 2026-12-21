#!/usr/bin/env node
// check-media-controls.mjs — find the video and audio players that feel cheap or lock people out:
// custom controls with no keyboard, videos with no captions track, controls that autohide with
// display:none, visibility:hidden or an unmount (so Tab can't reach them) or on a timer that ignores
// keyboard focus, seek bars that are a clickable div with no slider role or no spoken time, icon
// buttons with no name (or a name that doesn't follow play/pause), progress that steps four times a
// second from timeupdate, progress drawn with width transitions, autoplay that isn't muted, mute that
// sets the volume to 0 (so unmute can't come back), and shortcuts that scroll the page or fire while
// typing.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-media-controls.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: keyboard, captions, hidden-controls, seek-aria, labels, timeupdate,
//           progress-width, autoplay, mute-memory, shortcuts
// --json    machine-readable output
// --check   exit 1 when there are ✗ findings (for CI / pre-commit)
// --all     list every ? finding instead of folding them per file

import fs from 'node:fs';
import path from 'node:path';

// ---------- args ----------
const argv = process.argv.slice(2);
const opt = { dirs: [], only: null, json: false, check: false, all: false };
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--only') opt.only = new Set(argv[++i].split(',').map(s => s.trim()));
  else if (a === '--json') opt.json = true;
  else if (a === '--check') opt.check = true;
  else if (a === '--all') opt.all = true;
  else opt.dirs.push(a);
}
if (!opt.dirs.length) opt.dirs.push('.');
const RULES = ['keyboard', 'captions', 'hidden-controls', 'seek-aria', 'labels', 'timeupdate', 'progress-width', 'autoplay', 'mute-memory', 'shortcuts'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.vue', '.svelte', '.astro']);
const STYLE = new Set(['.css', '.scss', '.less', '.pcss']);
const files = [];
function walk(p, top) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p);
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^media-controls\.(js|css)$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext), dir: path.dirname(p) });
}
opt.dirs.forEach(d => walk(d, true));

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
/* text between the bracket at i and its partner, skipping strings, templates and comments */
function balanced(src, i) {
  const open = src[i], close = { '(': ')', '{': '}', '[': ']' }[open];
  let depth = 0;
  for (let k = i; k < src.length && k - i < 20000; k++) {
    const c = src[k];
    if (c === '"' || c === "'" || c === '`') { for (k++; k < src.length && src[k] !== c; k++) if (src[k] === '\\') k++; continue; }
    if (c === '/' && src[k + 1] === '/') { k = src.indexOf('\n', k); if (k < 0) break; continue; }
    if (c === '/' && src[k + 1] === '*') { k = src.indexOf('*/', k + 2); if (k < 0) break; k++; continue; }
    if (c === open) depth++;
    else if (c === close && --depth === 0) return src.slice(i + 1, k);
  }
  return src.slice(i + 1, i + 1400);
}
/* an opening tag from "<" at i: its attributes (quotes and {…} skipped) and the index after ">" */
function tagAt(src, i) {
  let k = i + 1, depth = 0;
  for (; k < src.length; k++) {
    const c = src[k];
    if (c === '"' || c === "'") { if (depth) continue; const j = src.indexOf(c, k + 1); if (j < 0) break; k = j; continue; }
    if (c === '{') depth++; else if (c === '}') depth--;
    else if (c === '>' && depth <= 0) break;
  }
  const raw = src.slice(i, k + 1), name = raw.match(/^<([\w.:-]+)/)?.[1] ?? '';
  return { name, attrs: raw.slice(name.length + 1, -1), end: k + 1, self: /\/\s*>$/.test(raw) };
}
/* the element's inside, up to its matching close tag (same name, nesting counted), capped */
function inner(src, t, cap = 6000) {
  if (t.self) return '';
  const re = new RegExp(`<(/?)${t.name.replace(/[.$]/g, '\\$&')}\\b[^>]*?(/?)>`, 'g'); re.lastIndex = t.end; let depth = 1, m;
  while ((m = re.exec(src)) && m.index - t.end < cap) { if (m[1]) { if (--depth === 0) return src.slice(t.end, m.index); } else if (!m[2]) depth++; }
  return src.slice(t.end, t.end + Math.min(cap, 1500));
}
const hasAttr = (attrs, name) => new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${name})(?=[\\s=/>]|$)(?!\\s*=\\s*\\{\\s*false\\s*\\})(?!\\s*=\\s*["']false["'])`, 'i').test(attrs);
const attrVal = (attrs, name) => { const m = attrs.match(new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${name})\\s*=\\s*(?:"([^"]*)"|'([^']*)'|\\{([^}]*)\\})`, 'i')); return m ? (m[1] ?? m[2] ?? m[3]) : null; };
const classes = attrs => [...attrs.matchAll(/(?:class|className|:class)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{([\s\S]*?)\}(?=\s|\/?$))/g)].map(m => m[1] ?? m[2] ?? m[3] ?? '').join(' ');
const decl = (body, prop) => { const m = body.match(new RegExp(`(?:^|[;{\\s])${prop}\\s*:\\s*([^;]+)`)); return m ? m[1].trim().replace(/\s*!important$/, '') : null; };

/* CSS → flat rules { sels, body, at } with nesting resolved, for .css/.scss/.less, <style> blocks and css`` templates */
function splitSel(s) { const out = []; let d = 0, cur = ''; for (const c of s) { if (c === '(' || c === '[') d++; if (c === ')' || c === ']') d--; if (c === ',' && !d) { out.push(cur.trim()); cur = ''; } else cur += c; } if (cur.trim()) out.push(cur.trim()); return out; }
function parseCss(text, offset, scss) {
  let t = text.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' '));
  if (scss) t = t.replace(/(^|[^:"'\\])\/\/[^\n]*/g, (m, p) => p + ' '.repeat(m.length - p.length));
  t = t.replace(/#\{[^}]*\}/g, m => 'x'.repeat(m.length));
  const out = [], stack = []; let buf = '', at = 0;
  for (let i = 0; i < t.length; i++) {
    const c = t[i];
    if (c === '"' || c === "'") { const j = t.indexOf(c, i + 1); if (j < 0) break; if (!buf.trim()) at = i; buf += t.slice(i, j + 1); i = j; continue; }
    if (c === '{') { const pre = buf.trim(); stack.push({ pre, at: offset + at, body: '', rule: !pre.startsWith('@') && !stack.some(f => /^@(-\w+-)?keyframes|^@font-face/.test(f.pre)) }); buf = ''; continue; }
    if (c === ';') { if (stack.length) stack.at(-1).body += buf + ';'; buf = ''; continue; }
    if (c === '}') {
      const f = stack.pop(); if (!f) { buf = ''; continue; }
      f.body += buf; buf = '';
      if (f.rule && f.pre) {
        let sels = [''];
        for (const g of [...stack.filter(s => s.rule), f]) {
          const next = [];
          for (const p of sels) for (const s of splitSel(g.pre)) next.push(!p ? s.replace(/&/g, '') : s.includes('&') ? s.replace(/&/g, p) : `${p} ${s}`);
          sels = next.slice(0, 60);
        }
        out.push({ sels, sel: sels.join(', '), body: f.body, at: f.at, media: stack.filter(s => /^@media/.test(s.pre)).map(s => s.pre).join(' ') });
      }
      continue;
    }
    if (!buf.trim() && /\S/.test(c)) at = i;
    buf += c;
  }
  return out;
}
function cssOf(f) {
  if (f.css) return f.css;
  const scss = /\.(scss|less)$/.test(f.ext);
  if (f.style) return f.css = parseCss(f.src, 0, scss);
  const out = [];
  for (const m of f.src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)) out.push(...parseCss(m[1], m.index + m[0].indexOf(m[1]), /lang=["'](scss|less)/.test(m[0])));
  for (const m of f.src.matchAll(/\b(?:styled(?:\.\w+|\([^)]*\))(?:\.attrs\([^`]*?\))?|css|createGlobalStyle)\s*`/g)) {
    const s = m.index + m[0].length, e = f.src.indexOf('`', s); if (e < 0) continue;
    const body = f.src.slice(s, e).replace(/\$\{[^}]*\}/g, x => '0'.repeat(x.length));
    out.push(...parseCss('._{' + body + '}', s - 3, true).map(r => ({ ...r, sels: r.sels.map(x => x.replace(/^\._/, '&')), sel: r.sel.replace(/(^|, )\._/g, '$1&') })));
  }
  return f.css = out;
}

// ---------- what counts as a player ----------
const markup = files.filter(f => !f.style && (/\.(jsx|tsx|html?|vue|svelte|astro)$/.test(f.ext) || /<(video|audio|button|div)\b/.test(f.src)));
/* libraries whose own controls already do keyboard, captions and names: their players aren't custom */
const LIB = /from\s+["'](video\.js|plyr|plyr-react|@vidstack\/[\w-]+|vidstack|media-chrome|@mux\/mux-player[\w-]*|shaka-player[\w/.-]*|@videojs\/[\w-]+|react-player|@u-wave\/react-youtube|react-youtube|hls-video-element|@?mediaelement)["']|<(media-controller|mux-player|media-player|vds-|video-js)\b|\bplayer\s*\(\s*[\w.]+\s*,|media-controls(\.js)?["']/;
const MEDIA = /<(video|audio)\b|HTMLVideoElement|HTMLAudioElement|HTMLMediaElement|new\s+Audio\(|\b\w*(video|player|media|audio)\w*(Ref)?(\.current)?\s*[?!]?\.\s*(play|pause)\s*\(|\.(paused|currentTime|playbackRate|requestPictureInPicture)\b/i;
const mediaFiles = new Set(files.filter(f => !f.style && MEDIA.test(f.src)).map(f => f.file));
const dirHas = (f, re) => files.some(g => g.dir === f.dir && !g.style && re.test(g.src));
const mediaDirs = new Set(files.filter(f => mediaFiles.has(f.file)).map(f => f.dir));
const playerCss = r => mediaFiles.has(r.f.file) || mediaDirs.has(r.f.dir) || /player|video|media|vjs|plyr|controls?\b|scrub|seek/i.test(r.sel);

const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: path.relative(process.cwd(), f.file) || f.file, line: idx == null ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });
const allCss = files.flatMap(f => cssOf(f).map(r => ({ ...r, f })));

/* every <video> / <audio> tag in markup, with what it holds */
/* comments blanked to spaces (same offsets), so "the share page's <video> element" in a doc comment isn't a tag */
const blank = m => m.replace(/[^\n]/g, ' ');
const codeOf = f => f.code ??= (/\.(html?|vue|svelte|astro)$/.test(f.ext) ? f.src.replace(/<!--[\s\S]*?-->/g, blank) : f.src)
  .replace(/\/\*[\s\S]*?\*\//g, blank).replace(/(^|[\s;{}(),])\/\/[^\n]*/g, (m, p) => p + blank(m.slice(p.length)));
const tags = [];
for (const f of markup) for (const m of codeOf(f).matchAll(/<(video|audio)(?=[\s>\/])/g)) {
  if (/[\w.$]/.test(f.code[m.index - 1] ?? '')) continue;                 // useRef<video>, Map<audio, …>: a type, not a tag
  const t = tagAt(f.code, m.index); if (/^\s*[|,\[\]&)]/.test(t.attrs)) continue;
  t.at = m.index; t.f = f; t.kind = m[1]; t.inside = inner(f.code, t, 4000);
  /* a camera or screen preview (srcObject, no src): live, silent, never captioned or seeked */
  t.live = !/(^|\s)(:|v-bind:)?src\s*=|\{\s*src\s*\}|\{\.\.\./.test(t.attrs) && !/<source\b/.test(t.inside) && /srcObject/.test(f.src);
  t.string = /\.(m?js|ts)$/.test(f.ext) && !/return\s*\(?\s*</.test(f.src);   // markup built in a string: we can't see what runs before it
  t.native = hasAttr(t.attrs, 'controls');
  t.decor = hasAttr(t.attrs, 'muted') && !t.native && (hasAttr(t.attrs, 'loop') || hasAttr(t.attrs, 'autoplay|autoPlay'));   // a silent loop or a muted demo
  t.hidden = /aria-hidden\s*=\s*\{?\s*["']?true|role\s*=\s*["']presentation/.test(t.attrs);
  tags.push(t);
}
/* a custom player: the page drives play()/pause() itself, from its own buttons or a media element without the browser's controls */
const customPlayer = f => mediaFiles.has(f.file) && !LIB.test(f.src) && /\.\s*(play|pause)\s*\(\s*\)|\.paused\b/.test(f.src) && (tags.some(t => t.f === f && !t.native && !t.decor && !t.live) || /<button\b|onClick|@click|on:click|addEventListener\(\s*["']click/.test(f.src));
const KEYS = /keydown|onKeyDown|@keydown|on:keydown|onkeydown|useHotkeys|useKeyPress|hotkeys\(|mousetrap|tinykeys|useKeyboard|useShortcut|key(?:Code|board)?\s*(?:===?|==)\s*["'`]?(?: |Space|ArrowLeft|ArrowRight|k|j|l|m|f|32|37|39)["'`]?|case\s+["'`](?: |Space|ArrowLeft|ArrowRight|k|K|j|l|KeyK|KeyJ|KeyL)["'`]/;
/* project facts are per package (the nearest package.json): a shortcuts module elsewhere in the same app
   turns a keyboard ✗ into a ? */
const roots = new Map();
const rootOf = file => { let d = path.dirname(path.resolve(file)); const seen = [];
  while (true) { if (roots.has(d)) break; seen.push(d); if (fs.existsSync(path.join(d, 'package.json')) || path.dirname(d) === d) { roots.set(d, d); break; } d = path.dirname(d); }
  const r = roots.get(d); seen.forEach(x => roots.set(x, r)); return r; };
files.forEach(f => f.root = rootOf(f.file));
const ACTS = /\.\s*(play|pause)\s*\(|currentTime|\b(togglePlay\w*|togglePause|seekTo|seekBy|skip(Forward|Back)\w*|toggleMute|setMuted|toggleFullscreen)\b|\.volume\b|playbackManager\.(playPause|seek|nextTrack|setVolume)/;
const keyRoots = new Set(files.filter(f => !f.style && KEYS.test(f.src) && ACTS.test(f.src)).map(f => f.root));
const mediaKeysIn = f => keyRoots.has(f.root);

// 1. keyboard: custom players with no keyboard at all
if (on('keyboard')) for (const f of files.filter(f => !f.style && customPlayer(f))) {
  if (KEYS.test(f.src) || dirHas(f, KEYS)) continue;
  if (tags.length && tags.filter(t => t.f === f).every(t => t.live)) continue;
  const t = tags.find(t => t.f === f && !t.native && !t.live);
  const native = tags.some(t => t.f === f && t.native);
  add('keyboard', f, t?.at ?? f.src.search(/\.\s*(play|pause)\s*\(/), !native && !mediaKeysIn(f), t ? `<${t.kind} ${clip(t.attrs).slice(0, 50)}>` : 'play()/pause() from custom buttons',
    'custom controls with no keyboard: a keyboard user can Tab to the buttons, but Space or K don\'t play, J/L and the arrows don\'t seek, M doesn\'t mute and F doesn\'t go full screen, all of which the browser\'s own controls did. Handle keydown on the player (player() in the runtime does every one of them, with on-screen feedback).');
}

// 2. captions: videos with no captions or subtitles track
if (on('captions')) for (const t of tags.filter(t => t.kind === 'video')) {
  if (t.hidden || t.live) continue;
  const track = /<track\b(?![^>]*kind\s*=\s*["'](chapters|metadata|descriptions)["'])/i.test(t.inside) || /\btracks\s*=|\bcaptions\s*=|\bsubtitles\s*=|textTracks|addTextTrack|\bcues\b|<Track\b/.test(t.inside + t.attrs);
  if (track || /addTextTrack|textTracks\s*\.\s*add|createElement\(\s*["']track["']|kind\s*:\s*["'](captions|subtitles)["']/.test(t.f.src)) continue;
  if (t.decor) { add('captions', t.f, t.at, false, `<video ${clip(t.attrs).slice(0, 56)}>`, 'a muted, looping or autoplaying video with no captions track: fine if it is decoration with no speech (then say so with aria-hidden="true" and keep it out of the reading order); if anyone speaks in it, it needs captions.'); continue; }
  add('captions', t.f, t.at, !t.string, `<video ${clip(t.attrs).slice(0, 56)}>`, 'a video with no captions or subtitles <track>: deaf and hard-of-hearing viewers get nothing, and so does everyone watching with the sound off (most phone viewing). Add <track kind="captions" src="….vtt" srclang="en" label="English"> and a CC button that shows when a track exists.');
}

// 3. hidden-controls: autohide that keyboard users can't get back
if (on('hidden-controls')) {
  const CTRL = /control|toolbar|chrome|overlay|\bbar\b|-bar|ui\b|hud|scrub|seek|timeline/i, STATE = /idle|inactive|hide|hidden|autohide|user-inactive|fade|faded|\[data-idle|:not\(:hover\)/i;
  const rules = allCss.filter(r => playerCss(r));
  for (const r of rules) {
    const sel = r.sels.find(s => CTRL.test(s.split(/\s+/).pop() ?? '') && STATE.test(s));
    if (!sel) continue;
    const disp = decl(r.body, 'display'), vis = decl(r.body, 'visibility');
    if (disp === 'none' || vis === 'hidden')
      add('hidden-controls', r.f, r.at, true, `${clip(sel)} { ${disp === 'none' ? 'display: none' : 'visibility: hidden'} }`, 'idle controls hidden with display:none or visibility:hidden can\'t take focus: Tab skips straight past the player and a keyboard user never gets the controls back. Fade them with opacity (and pointer-events: none), keep them focusable, and show them again on focusin.');
  }
  for (const r of rules) {
    const sel = r.sels.find(s => /:hover\b/.test(s) && CTRL.test(s.split(/\s+/).pop() ?? '')); if (!sel) continue;
    if (!/opacity\s*:\s*1|visibility\s*:\s*visible|display\s*:\s*(flex|block|grid)|transform\s*:\s*(none|translate\w*\(\s*0)/.test(r.body)) continue;
    const target = (sel.split(/\s+/).pop() ?? '').replace(/:hover/g, '');
    if (rules.some(x => x.f.dir === r.f.dir && /:focus-within|:focus-visible|\[data-controls|\.(?:show|visible|active)\b/.test(x.sel) && x.sel.includes(target))) continue;
    if (cssOf(r.f).some(x => /:focus-within/.test(x.sel))) continue;
    add('hidden-controls', r.f, r.at, true, `${clip(sel)} { … }`, 'the controls appear only on :hover: a keyboard user tabs into buttons that are invisible, and a touch screen never shows them at all. Add :focus-within (and a state the script sets on touch) to the same rule.');
  }
  for (const f of files.filter(f => !f.style && mediaFiles.has(f.file))) {
    for (const m of f.src.matchAll(/\{\s*!?\s*(\w*(?:show|visible|isVisible|controlsVisible|showControls|isActive|active|idle|isIdle|hover(?:ed|ing)?|isHover(?:ed|ing)?|userActive)\w*)\s*(?:&&|\?)\s*\(?\s*<\s*(\w*Control\w*|\w*Toolbar\w*|div\b[^>]*?(?:control|toolbar|bar)\w*)/gi))
      add('hidden-controls', f, m.index, true, m[0], `the controls are unmounted while ${m[1]} is false: whatever had focus inside them is destroyed, focus drops to <body>, and Tab can't reach the player's buttons until the mouse moves. Keep them mounted and fade them with opacity instead.`);
    const timer = f.src.match(/setTimeout\s*\(\s*(?:\(\)\s*=>|function\s*\(\))\s*\{?\s*[^;]{0,80}?\b(set\w*(?:Controls|ControlsVisible|ShowControls|Ui|UI|Chrome|Overlay|Toolbar|Idle|UserActive|Hud|Bar)\w*\s*\(\s*(?:false|true)\s*\)|classList\.(?:add|remove)\(\s*["'][\w-]*(?:idle|controls-hidden|hide-controls|inactive|user-inactive|controls-visible|show-controls)[\w-]*["'])/i);
    if (timer && !/activeElement|focus-within|:focus-visible|onFocus|focusin|matches\(\s*["']:focus|\.contains\(\s*document\.activeElement|hasFocus|isFocus/.test(f.src))
      add('hidden-controls', f, timer.index, false, timer[0], 'the controls hide on a timer that never checks focus: while someone is tabbing through them or adjusting the volume with the arrows, they fade out from under the keyboard. Skip the hide while document.activeElement is inside the controls (and while a menu is open or the pointer is over the bar).');
  }
}

// 4. seek-aria: seek bars a keyboard and a screen reader can't use or read
if (on('seek-aria')) for (const f of markup.filter(f => mediaFiles.has(f.file) || /seek|scrub|timeline|progress/i.test(f.src) && /video|audio|player/i.test(f.src))) {
  for (const m of f.src.matchAll(/<(div|span|Box|li)\b/g)) {
    const t = tagAt(f.src, m.index), c = classes(t.attrs) + ' ' + (attrVal(t.attrs, 'ref|id|data-testid') ?? '');
    if (!/seek|scrub|timeline|progress|scrubber|playbar|play-bar|progress-bar|track/i.test(c)) continue;
    if (!/\b(onClick|onMouseDown|onPointerDown|onTouchStart|@click|@mousedown|@pointerdown|on:click|on:pointerdown|onclick|onmousedown)\s*=/.test(t.attrs)) continue;
    if (/role\s*=\s*\{?["']slider/.test(t.attrs)) continue;
    add('seek-aria', f, m.index, true, `<${t.name} class="${clip(c).slice(0, 40)}" onClick…>`, 'a seek bar that is a clickable <div>: it isn\'t in the tab order, arrows don\'t move it, and a screen reader hears nothing. Give it role="slider", tabindex="0", aria-label="Seek", aria-valuemin/max/now and aria-valuetext in words ("4 minutes 12 seconds of 18 minutes"), or use <input type="range">.');
  }
  for (const m of f.src.matchAll(/<\w+\b[^>]*role\s*=\s*\{?["']slider["']/g)) {
    const t = tagAt(f.src, m.index), c = classes(t.attrs) + (attrVal(t.attrs, 'aria-label') ?? '');
    if (/volume/i.test(c)) continue;
    if (!/aria-valuenow|ariaValueNow|:aria-valuenow/.test(t.attrs)) add('seek-aria', f, m.index, true, `<${t.name} role="slider">`, 'a slider with no aria-valuenow: screen readers announce it as a slider with no value. Set aria-valuemin, aria-valuemax and aria-valuenow, and update them as it plays (once a second is enough).');
    else if (!/aria-valuetext|ariaValueText/.test(t.attrs)) add('seek-aria', f, m.index, false, `<${t.name} role="slider" aria-valuenow…>`, 'a seek slider with no aria-valuetext reads "252" or "23 percent". Add aria-valuetext in words: "4 minutes 12 seconds of 18 minutes 40 seconds".');
  }
  for (const m of f.src.matchAll(/<progress\b[^>]*?(onClick|@click|on:click|onclick|onMouseDown)/g))
    add('seek-aria', f, m.index, true, clip(m[0]), '<progress> is output, not input: clicking it seeks for a mouse but a keyboard can\'t focus it and a screen reader calls it a progress bar. Use role="slider" or <input type="range"> for seeking.');
  for (const m of f.src.matchAll(/<input\b[^>]*type\s*=\s*["']range["'][^>]*>/g)) {
    const t = m[0]; if (/volume/i.test(t)) continue;
    if (/(seek|progress|time|scrub|currentTime|position)/i.test(t) && !/aria-valuetext|ariaValueText/.test(t)) add('seek-aria', f, m.index, false, clip(t), 'a seek range with no aria-valuetext reads its raw value ("252"). Add aria-valuetext with the time in words.');
  }
}

// 5. labels: icon buttons in players with no name, or a name that doesn't follow the state
if (on('labels')) for (const f of markup.filter(f => mediaFiles.has(f.file))) {
  for (const m of f.src.matchAll(/<(button|Button|IconButton)\b/g)) {
    const t = tagAt(f.src, m.index), body = inner(f.src, t, 1500);
    if (/aria-hidden\s*=\s*\{?\s*["']?true/.test(t.attrs)) continue;   // a decorative twin of a named button
    const named = /aria-label|ariaLabel|aria-labelledby|:aria-label|\btitle\s*=|\blabel\s*=/.test(t.attrs) || /class(Name)?\s*=\s*["'][^"']*(sr-only|visually-hidden|screen-reader)/.test(body);
    const text = body.replace(/<(svg|[A-Z]\w*Icon|Icon\w*|[A-Z]\w*)\b[\s\S]*?(\/>|<\/\1>)/g, '').replace(/\{[^}]*\}/g, m => /["'`][A-Za-z]{3,}/.test(m) ? 'x' : '').replace(/<[^>]+>/g, '').trim();
    const iconish = /<svg|Icon\b|<[A-Z]\w*(Play|Pause|Volume|Mute|Speaker|Expand|Fullscreen|Maximize|Minimize|Captions|Subtitles|Pip|PictureInPicture|Settings|Gear|Forward|Rewind|Replay|Skip)\w*|\b(Play|Pause|Volume\w*|Mute\w*|Fullscreen\w*)\s*\/>/.test(body);
    if (!named && !text && iconish) add('labels', f, m.index, true, `<${t.name}>${clip(body).slice(0, 40)}</${t.name}>`, 'an icon button with no accessible name: a screen reader says "button". Add aria-label with the action ("Play", "Mute", "Full screen", "Captions") and keep the icon aria-hidden.');
    const fixed = attrVal(t.attrs, 'aria-label');
    if (fixed && /^(play|pause|mute|unmute)$/i.test(fixed.trim()) && /(paused|playing|isPlaying|muted|isMuted)\s*\?/.test(body))
      add('labels', f, m.index, true, `aria-label="${fixed}"`, `the icon changes with the state but the name is always "${fixed}": a screen reader user can\'t tell whether it will play or pause. Bind the label to the state (paused ? "Play" : "Pause"), or keep one name and use aria-pressed.`);
  }
}

// 6. timeupdate: progress that steps 4 times a second
if (on('timeupdate')) for (const f of files.filter(f => !f.style && mediaFiles.has(f.file))) {
  if (/requestAnimationFrame|requestVideoFrameCallback|useAnimationFrame|useRafLoop|gsap\.ticker/.test(f.src)) continue;
  const m = f.src.match(/(onTimeUpdate\s*=\s*\{?|@timeupdate\s*=|on:timeupdate\s*=|addEventListener\(\s*["']timeupdate["']|ontimeupdate\s*=)[\s\S]{0,300}?\b(set\w*(Progress|Time|Position|Current|Played|Percent)\w*\s*\(|style\.(width|transform|left)|\.value\s*=|progress\w*\s*=)/);
  if (m) add('timeupdate', f, m.index, false, m[0].slice(0, 70), 'progress drawn from timeupdate moves in steps: the event fires about 4 times a second (every 250 ms in Chrome, up to 1 s in Safari), so the bar ticks instead of gliding, which shows on a long bar and on a 120 Hz screen. Read currentTime in a requestAnimationFrame loop while playing (requestVideoFrameCallback for frame accuracy), keep timeupdate for the text.');
}

// 7. progress-width: the played fill animated with width
if (on('progress-width')) {
  for (const r of allCss.filter(r => playerCss(r) && /progress|played|fill|seek|scrub|buffer|elapsed|current/i.test(r.sel))) {
    const tr = decl(r.body, 'transition') ?? decl(r.body, 'transition-property') ?? '';
    if (/\bwidth\b|\ball\b/.test(tr) && /progress|played|fill|elapsed|current/i.test(r.sel.split(/\s+/).pop() ?? ''))
      add('progress-width', r.f, r.at, false, `${clip(r.sel)} { transition: ${clip(tr)} }`, 'the played fill transitions its width: every update starts a new transition, so the bar trails 100–300 ms behind the time, overshoots on pause and relayouts every frame. Draw it with transform: scaleX(fraction) (transform-origin: left) set every frame with no transition; animate only a seek you asked for.');
  }
  for (const f of markup.filter(f => mediaFiles.has(f.file))) for (const m of f.src.matchAll(/width\s*:\s*[`"']?\$?\{?\s*[\w.()]*?\b(progress|played|percent|currentTime|position|elapsed)\b[^,;\n]{0,40}?%/gi)) {
    const near = f.src.slice(Math.max(0, m.index - 400), m.index + 200);
    if (/transition/.test(near) || allCss.some(r => r.f.dir === f.dir && /transition[^;]*\b(width|all)\b/.test(r.body))) add('progress-width', f, m.index, false, m[0], 'the progress fill is a width with a transition: it lags behind the time and relayouts every update. Use transform: scaleX() with no transition while playing.');
  }
}

// 8. autoplay: blocked unless muted, full screen on old iPhones without playsinline
if (on('autoplay')) for (const t of tags) {
  if (!hasAttr(t.attrs, 'autoplay|autoPlay') || t.live) continue;
  if (!hasAttr(t.attrs, 'muted') && !/defaultMuted|\.muted\s*=\s*true/.test(t.f.src))
    add('autoplay', t.f, t.at, !t.string, `<${t.kind} ${clip(t.attrs).slice(0, 56)}>`, 'autoplay without muted: Chrome, Safari and Firefox block it (play() rejects with NotAllowedError), so it sits on its poster with nothing saying why, or it blasts sound at someone who didn\'t ask. Add muted (and offer a clear unmute), or start on a click.');
  if (t.kind === 'video' && !hasAttr(t.attrs, 'playsinline|playsInline|webkit-playsinline'))
    add('autoplay', t.f, t.at, false, `<video ${clip(t.attrs).slice(0, 56)}>`, 'autoplay with no playsinline: iPhones before iOS 10 and some in-app browsers take it full screen. Add playsinline.');
}

// 9. mute-memory: mute that forgets the level
if (on('mute-memory')) for (const f of files.filter(f => !f.style && mediaFiles.has(f.file))) {
  const m = f.src.match(/\b(\w*[mM]ute\w*)\s*(?:=|\(|:)[\s\S]{0,260}?(\.volume\s*=\s*0(?![.\d])|set\w*Volume\s*\(\s*0\s*\)|volume\s*:\s*0(?![.\d]))/);
  if (m && !/\.muted\s*=|muted\s*[:=]\s*(!|true|\w*[mM]ute)|setMuted|\bmuted=\{/.test(f.src.slice(m.index, m.index + 500)))
    add('mute-memory', f, m.index, true, m[0].slice(0, 60), 'mute sets the volume to 0, so unmuting has nowhere to return to: people unmute into silence, or into a default 100% that is far too loud. Toggle media.muted and leave volume alone; when the slider is dragged to 0, remember the last level and restore it on unmute.');
}

// 10. shortcuts: Space that scrolls the page, keys that fire while typing
if (on('shortcuts')) for (const f of files.filter(f => !f.style && (mediaFiles.has(f.file) || dirHas(f, MEDIA)))) {
  for (const m of f.src.matchAll(/(addEventListener\(\s*["']keydown["']\s*,\s*|onKeyDown\s*=\s*\{\s*|@keydown(?:\.\w+)*\s*=\s*["']?|on:keydown\s*=\s*\{\s*)([\w$.]*)/g)) {
    /* the handler itself: inline, or the function the name points to */
    const name = m[2].split('.').pop(), def = name && !/^(function|async)$/.test(name) ? f.src.search(new RegExp(`(?:const|let|var|function)\\s+${name}\\b|\\b${name}\\s*[:=]\\s*(?:async\\s*)?(?:\\(|function)`)) : -1;
    const from = def >= 0 ? def : m.index, brace = f.src.indexOf('{', from + (def >= 0 ? 0 : m[0].length - m[2].length));
    const body = brace >= 0 && brace - from < 400 ? f.src.slice(from, brace) + '{' + balanced(f.src, brace) + '}' : f.src.slice(m.index, m.index + 1400);
    if (!ACTS.test(body)) continue;
    const global = /(window|document)\s*\.\s*addEventListener\(\s*["']keydown/.test(f.src.slice(Math.max(0, m.index - 30), m.index + 30));
    if (/["'` ](?: |Space)["'`]|\bkey(?:Code)?\s*===?\s*32\b|code\s*===?\s*["']Space/.test(body) && !/preventDefault/.test(body))
      add('shortcuts', f, m.index, true, m[0], 'Space toggles playback without preventDefault(): the page scrolls down at the same moment, and the player slides out of view as it starts. Call e.preventDefault() for every key you handle.');
    if (global && !/(tagName|nodeName|isContentEditable|\bis\w*(?:Form|Input|Editable|Typing|Text|Field)\w*\s*\(|closest\(\s*["'](input|textarea|\[contenteditable)|instanceof\s+HTML(Input|TextArea)Element|target\s*!==?\s*document\.body|activeElement)/.test(body))
      add('shortcuts', f, m.index, true, m[0], 'a page-wide keydown for player shortcuts that doesn\'t check where the user is typing: a K or a space typed in the comment box pauses the video. Return early when the target is an input, textarea, select or contenteditable (and when a modifier key is held).');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const players = files.filter(f => !f.style && customPlayer(f)).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, media: mediaFiles.size, customPlayers: players, videos: tags.filter(t => t.kind === 'video').length, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${mediaFiles.size} with media.  <video>/<audio> tags: ${tags.length} · custom players: ${players} · captions tracks: ${tags.filter(t => /<track\b/i.test(t.inside)).length}\n`);
  for (const r of RULES) {
    const list = found.filter(x => x.rule === r).sort((a, b) => b.sure - a.sure || a.file.localeCompare(b.file) || a.line - b.line);
    if (!list.length) continue;
    console.log(`■ ${r}  ${list.filter(x => x.sure).length} ✗ · ${list.filter(x => !x.sure).length} ?`);
    const folded = new Map();
    for (const x of list) {
      const same = list.filter(y => !y.sure && !x.sure && y.file === x.file && y.msg === x.msg);
      if (!opt.all && !x.sure && same.length > 3) {
        if (folded.has(x.file + x.msg)) continue; folded.set(x.file + x.msg, 1);
        console.log(`    ? ${x.file}  ${same.length}× lines ${same.slice(0, 8).map(y => y.line).join(', ')}${same.length > 8 ? '…' : ''}`);
        console.log(`      ${x.msg}`); continue;
      }
      console.log(`    ${x.sure ? '✗' : '?'} ${x.file}${x.line ? ':' + x.line : ''}  ${x.snippet}`);
      console.log(`      ${x.msg}`);
    }
    console.log('');
  }
  console.log(`${sure} problem${sure === 1 ? '' : 's'} (✗)${unsure ? `, ${unsure} to check by eye (?)` : ''}.`);
  console.log('Heuristic: read each one in context before changing it.');
}
if (opt.check && sure) process.exit(1);
