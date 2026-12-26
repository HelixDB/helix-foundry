#!/usr/bin/env node
// check-editor-craft.mjs — find the rich-text editors that behave like a bare <div contenteditable>: floating
// toolbars and menus positioned from the mouse (or the element around the selection) instead of the selection's
// own rect, toolbar buttons that steal the selection, slash, mention and suggestion menus with no listbox
// roles or aria-activedescendant, editors with no markdown shortcuts (or with them switched off), mention chips
// the caret can walk into or that read as nothing, placeholders that can't work on contenteditable or that show
// on every empty line, drag handles with no name and no keyboard move, and paste handlers that drop the
// clipboard's HTML straight into the document.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-editor-craft.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: toolbar-anchor, toolbar-focus, listbox, shortcuts, mention-aria, placeholder,
//           drag-handle, paste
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
const RULES = ['toolbar-anchor', 'toolbar-focus', 'listbox', 'shortcuts', 'mention-aria', 'placeholder', 'drag-handle', 'paste'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures', 'test', 'tests', 'e2e']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.vue', '.svelte', '.astro']);
const STYLE = new Set(['.css', '.scss', '.less', '.pcss']);
const files = [], pkgs = new Map();
function walk(p, top) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p);
  if (base === 'package.json') { try { pkgs.set(path.dirname(p), JSON.parse(fs.readFileSync(p, 'utf8'))); } catch {} return; }
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^editor-craft\.(js|css)$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext) });
}
opt.dirs.forEach(d => walk(d, true));

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
/* an opening tag from "<" at i: its attributes (quotes and {…} skipped) and the index after ">" */
function tagAt(src, i) {
  let k = i + 1, depth = 0;
  for (; k < src.length && k - i < 4000; k++) {
    const c = src[k];
    if ((c === '"' || c === "'") && !depth) { const j = src.indexOf(c, k + 1); if (j < 0) break; k = j; continue; }
    if (c === '{') depth++; else if (c === '}') depth--;
    else if (c === '>' && depth <= 0) break;
  }
  const raw = src.slice(i, k + 1), name = raw.match(/^<([\w.:-]+)/)?.[1] ?? '';
  return { name, attrs: raw.slice(name.length + 1, -1), end: k + 1, self: /\/\s*>$/.test(raw) };
}
function inner(src, t, cap = 4000) {
  if (t.self) return '';
  const re = new RegExp(`<(/?)${t.name.replace(/[.$]/g, '\\$&')}\\b[^>]*?(/?)>`, 'g'); re.lastIndex = t.end; let depth = 1, m;
  while ((m = re.exec(src)) && m.index - t.end < cap) { if (m[1]) { if (--depth === 0) return src.slice(t.end, m.index); } else if (!m[2]) depth++; }
  return src.slice(t.end, t.end + Math.min(cap, 1500));
}
const classes = attrs => [...attrs.matchAll(/(?:class|className|:class)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{([\s\S]*?)\}(?=\s|\/?$))/g)].map(m => m[1] ?? m[2] ?? m[3] ?? '').join(' ');
/* CSS rules { sel, body, at } from .css files, <style> blocks and css`` templates (nesting flattened by one level) */
function cssOf(f) {
  if (f.css) return f.css;
  const out = [], push = (text, off) => {
    const t = text.replace(/\/\*[\s\S]*?\*\//g, m => ' '.repeat(m.length));
    for (const m of t.matchAll(/([^{};]+)\{([^{}]*)\}/g)) out.push({ sel: m[1].trim(), body: m[2], at: off + m.index + m[0].indexOf(m[1].trim()) });
  };
  if (f.style) push(f.src, 0);
  else {
    for (const m of f.src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)) push(m[1], m.index + m[0].indexOf(m[1]));
    for (const m of f.src.matchAll(/\b(?:css|styled(?:\.\w+|\([^)]*\)))\s*`([\s\S]*?)`/g)) push(m[1], m.index + m[0].indexOf(m[1]));
  }
  return f.css = out;
}
const pkgOf = file => { let d = path.dirname(path.resolve(file)); while (true) { if (pkgs.has(d)) return d; const up = path.dirname(d); if (up === d) return '.'; d = up; } };
const rel = f => path.relative(process.cwd(), f) || f;

const found = [];
function add(rule, f, index, sure, snippet, msg) {
  if (!on(rule)) return;
  const line = index == null ? 0 : lineAt(f, index);
  if (found.some(x => x.rule === rule && x.file === rel(f.file) && x.line === line && (x.msg === msg || index != null && x.msg.slice(0, 40) === msg.slice(0, 40)))) return;
  found.push({ rule, file: rel(f.file), line, sure, snippet: clip(snippet ?? ''), msg });
}

// ---------- what counts as an editor ----------
const EDITOR_RE = /contenteditable|contentEditable|\bProseMirror\b|@tiptap\/|from ['"]lexical|@lexical\/|slate-react|from ['"]slate['"]|\bquill\b|draft-js|\bEditorView\b|\buseEditor\(|\bBubbleMenu\b|\bFloatingMenu\b|\bcreateEditor\(|@blocknote\/|\buseCreateBlockNote\b|\bEditorJS\b/;
const editorFiles = files.filter(f => !f.style && EDITOR_RE.test(f.src));
const editorPkgs = new Set(editorFiles.map(f => pkgOf(f.file)));
const pkgText = new Map();
for (const f of files) { const p = pkgOf(f.file); pkgText.set(p, (pkgText.get(p) ?? '') + '\n' + f.src); }
const deps = p => { const j = pkgs.get(p) ?? {}; return { ...j.dependencies, ...j.devDependencies, ...j.peerDependencies }; };
const LIB_LISTBOX = /from ['"](cmdk|@radix-ui\/react-(popover|dropdown-menu|select|context-menu)|@headlessui\/\w+|react-aria(-components)?|@react-aria\/\w+|downshift|@ariakit\/\w+|@base-ui-components?\/\w+|@mantine\/core|@blocknote\/(mantine|shadcn|ariakit))['"]|\b(Command\.(Item|List)|CommandItem|ComboboxOption|ListBoxItem|useListBox|useCombobox|Listbox\.Option|MenuItem)\b/;

// 1. toolbar-anchor: floating UI positioned from the mouse, or from the element around the selection
if (on('toolbar-anchor')) for (const f of editorFiles) {
  const rangeGeo = /getRangeAt\([^)]*\)\.getBoundingClientRect|getClientRects\(\)|range\w*\.getBoundingClientRect|coordsAtPos|posToDOMRect|caretRect|rangeRect|getDOMRange|ReactEditor\.toDOMRange|BubbleMenu|FloatingMenu|useFloating|computePosition|getVirtualElement|createDOMRange|\.getRangeRect|SuggestionMenuController|FormattingToolbarController/;
  const hasRange = rangeGeo.test(f.src);
  for (const m of f.src.matchAll(/\b(?:left|top|x|y|translate|transform)\b\s*[:=]\s*[^;,\n]{0,60}?\b(?:e|ev|evt|event|mouse\w*)\.(clientX|clientY|pageX|pageY|offsetX|offsetY)\b/g)) {
    const around = f.src.slice(Math.max(0, m.index - 600), m.index + 300);
    if (!/toolbar|bubble|menu|popover|popup|tooltip|floating|suggest|format|mention|slash/i.test(around)) continue;
    if (/drag|resize|pointermove|onPointerMove|cursor-?pos|context\s*menu|contextmenu|onContextMenu/i.test(around)) continue;
    if (/posAtCoords|caretPositionFromPoint|caretRangeFromPoint|elementFromPoint|elementsFromPoint|hitTest/.test(f.src.slice(Math.max(0, m.index - 120), m.index))) continue;   // hit-testing, not placing
    add('toolbar-anchor', f, m.index, !hasRange, m[0], `a floating ${/menu|slash|suggest|mention/i.test(around) ? 'menu' : 'toolbar'} is placed at the mouse (${m[1]}), so it lands wherever the drag ended, jumps when the selection is made with the keyboard, and drifts away from the text. Anchor it to the selection: getSelection().getRangeAt(0).getClientRects() (the runtime's rangeRect()/caretRect(), ProseMirror's coordsAtPos, Lexical's createDOMRange) and centre it over the first line.`);
  }
  for (const m of f.src.matchAll(/\b(anchorNode|focusNode|startContainer|endContainer)\b(?:\?)?\.(parentElement|parentNode)\b[^;\n]{0,40}\.getBoundingClientRect\(\)/g))
    add('toolbar-anchor', f, m.index, false, m[0], `the rect of the element around the selection, not of the selection: a toolbar for three words in a long paragraph centres on the whole paragraph. Use range.getClientRects() (rangeRect()) and fall back to the element only for an empty block.`);
  if (/selectionchange/.test(f.src) && /\{\s*\w*(selection|showToolbar|toolbarOpen|isSelected|hasSelection)\w*\s*&&\s*\(?\s*<\s*(\w*(Toolbar|Bubble|Menu|Popover)\w*)/i.test(f.src) && !/mouseup|pointerup|onMouseUp|onPointerUp|isDragging|pointerDown|mouseDown/i.test(f.src)) {
    const m = f.src.match(/\{\s*\w*(selection|showToolbar|toolbarOpen|isSelected|hasSelection)\w*\s*&&\s*\(?\s*<\s*(\w*(Toolbar|Bubble|Menu|Popover)\w*)/i);
    add('toolbar-anchor', f, m.index, false, m[0], `the toolbar mounts on every selectionchange, which fires on each character of a drag: it pops in and out under the pointer (the flicker). Keep one toolbar mounted, show it after pointerup (or after ~300 ms of a keyboard selection holding still) and move it with a transform while it's open.`);
  }
}

// 2. toolbar-focus: toolbar buttons that take the selection away
if (on('toolbar-focus')) for (const f of editorFiles) {
  if (!/toolbar|bubble|formatting/i.test(f.src)) continue;
  const keeps = /on(Mouse|Pointer)Down=\{[\s\S]{0,160}?preventDefault|mousedown['"][^)]{0,200}preventDefault|@mousedown\.prevent|on:mousedown\|preventDefault|\.focus\(\)\s*\.|chain\(\)\s*\.focus\(\)|editor\.focus\(\)|restoreSelection|savedRange|saveSelection|ReactEditor\.focus|\bfocus\(\)\.toggle|BubbleMenu|FormattingToolbar/.test(f.src);
  if (keeps) continue;
  for (const m of f.src.matchAll(/<(button|Button|IconButton|ToolbarButton)\b/g)) {
    const t = tagAt(f.src, m.index);
    if (!/onClick|@click|on:click/.test(t.attrs)) continue;
    const near = f.src.slice(Math.max(0, m.index - 1500), m.index);
    if (!/toolbar|bubble|format/i.test(near + t.attrs)) continue;
    if (!/bold|italic|underline|strike|link|code|toggle|format|mark|execCommand|heading/i.test(t.attrs + inner(f.src, t, 400))) continue;
    if (/on(Mouse|Pointer)Down\s*=\s*\{[\s\S]*preventDefault/.test(t.attrs)) continue;
    add('toolbar-focus', f, m.index, t.name === 'button', f.src.slice(m.index, t.end), `a formatting button with only a click handler: the mousedown moves focus to the button and collapses the selection before the click runs, so Bold applies to nothing (or the toolbar closes under the pointer). Add onMouseDown={e => e.preventDefault()} on the toolbar (the runtime's toolbar() does), or restore focus with editor.chain().focus().`);
    break;
  }
}

// 3. listbox: slash, mention and suggestion menus without roles
if (on('listbox')) for (const f of files.filter(f => !f.style)) {
  if (!/slash|suggestion|mention|autocomplete|typeahead|commandMenu|command-menu|CommandList|SlashMenu|MentionList|blockMenu|insertMenu/i.test(f.src)) continue;
  if (LIB_LISTBOX.test(f.src)) continue;
  const lists = [...f.src.matchAll(/\.map\(\s*\(?\s*(\w+)[^)]*\)?\s*=>\s*\(?\s*<\s*(\w+)\b/g)].filter(m => {
    const t = tagAt(f.src, f.src.indexOf('<', m.index + m[0].length - m[2].length - 2));
    return /onClick|onMouseDown|onSelect|@click|on:click|onPointerDown/.test(t.attrs) && /item|command|suggest|mention|option|user|person|member/i.test(m[1] + t.attrs);
  });
  const dom = [...f.src.matchAll(/createElement\(\s*['"](div|li|button)['"]\s*\)[\s\S]{0,400}?addEventListener\(\s*['"](click|mousedown)/g)]
    .filter(m => /item|command|suggest|mention|option/i.test(f.src.slice(Math.max(0, m.index - 300), m.index + 400)));
  const hits = [...lists, ...dom];
  if (!hits.length) continue;
  const hasListbox = /role\s*[=:]\s*\{?\s*["']listbox["']|setAttribute\(\s*['"]role['"]\s*,\s*['"]listbox/.test(f.src);
  const hasOption = /role\s*[=:]\s*\{?\s*["']option["']|setAttribute\(\s*['"]role['"]\s*,\s*['"]option/.test(f.src);
  const hasActive = /aria-activedescendant|ariaActiveDescendant|aria-selected|ariaSelected/.test(f.src);
  const m = hits[0], custom = /^<\s*[A-Z]/.test(m[0].slice(m[0].lastIndexOf('<'))), editorish = EDITOR_RE.test(f.src) || /slash|mention|suggestionmenu|typeahead/i.test(path.basename(f.file));
  if (!hasListbox && !hasOption)
    add('listbox', f, m.index, !custom && editorish, m[0], `a suggestion menu built from clickable rows with no role="listbox" / role="option": a screen reader hears nothing when it opens and nothing as the arrow keys move, and the caret stays in the editor so focus can't tell it either. Give the list role="listbox" and an id, each row role="option" with an id and aria-selected, and set aria-controls and aria-activedescendant on the editor while it's open (the runtime's suggest() does all of this).`);
  else if (!hasActive)
    add('listbox', f, m.index, false, m[0], `the menu has listbox roles but nothing says which row is active: set aria-selected on the active option and aria-activedescendant (its id) on the editor, so the arrow keys are announced while focus stays in the text.`);
}

// 4. shortcuts: editors with no markdown input rules, or with them turned off
if (on('shortcuts')) for (const p of editorPkgs) {
  const txt = pkgText.get(p) ?? '', d = deps(p), inPkg = editorFiles.filter(f => pkgOf(f.file) === p);
  const first = (re) => { for (const f of inPkg) { const m = f.src.match(re); if (m) return [f, m]; } return null; };
  let hit;
  if ((hit = first(/enableInputRules\s*:\s*(false|\[\s*\])/))) add('shortcuts', hit[0], hit[1].index, true, hit[1][0], `input rules are switched off, so "## ", "- ", "1. ", "> " and \`\`\` stay literal text: the shortcuts every Notion, Linear and GitHub user types by reflex do nothing. Turn them back on (or list the ones to keep) and keep Backspace-to-undo.`);
  else if (/@lexical\//.test(txt) && /LexicalComposer|createEditor/.test(txt) && !/MarkdownShortcutPlugin|registerMarkdownShortcuts/.test(txt) && (hit = first(/LexicalComposer|createEditor\(/)))
    add('shortcuts', hit[0], hit[1].index, true, hit[1][0], `a Lexical editor without MarkdownShortcutPlugin (or registerMarkdownShortcuts): typing "## " or "- " does nothing. Add the plugin with the TRANSFORMERS you support.`);
  else if (/\bEditorView\b/.test(txt) && /prosemirror-view/.test(txt) && !/@tiptap|inputRules\s*\(|InputRule/.test(txt) && (hit = first(/new\s+EditorView\(/)))
    add('shortcuts', hit[0], hit[1].index, true, hit[1][0], `a ProseMirror view with no inputRules plugin: no markdown shortcuts. Add inputRules({ rules: [textblockTypeInputRule(/^(#{1,3})\\s$/, …), wrappingInputRule(/^\\s*([-+*])\\s$/, …), …] }).`);
  else if (/slate-react|from ['"]slate['"]/.test(txt) && !/withShortcuts|SHORTCUTS|onDOMBeforeInput|insertText\s*=|markdown/i.test(txt) && (hit = first(/createEditor\(|<Slate\b|<Editable\b/)))
    add('shortcuts', hit[0], hit[1].index, false, hit[1][0], `a Slate editor with no markdown shortcuts plugin (withShortcuts): "## " and "- " stay text. Override editor.insertText to convert the block when a space follows a marker at the block's start.`);
  else if (/\bquill\b/i.test(txt) && !d['quill-markdown-shortcuts'] && !/markdownShortcuts|quill-markdown/.test(txt) && (hit = first(/new\s+Quill\(/)))
    add('shortcuts', hit[0], hit[1].index, false, hit[1][0], `Quill has no markdown shortcuts of its own; add quill-markdown-shortcuts (or keyboard bindings for "## ", "- ", "1. ", "> ").`);
  else if (!/@tiptap|lexical|slate|prosemirror|quill|draft-js|@blocknote|editorjs/i.test(txt + JSON.stringify(d)) && (hit = first(/contenteditable\s*=\s*["'{]?\s*(true|["']true["']|"")|contentEditable\s*(=|:)\s*\{?\s*(true|["']true["'])/))
    && !/insertText|beforeinput|onBeforeInput|inputType|turnInto|shortcuts\(|editor-craft/.test(txt))
    add('shortcuts', hit[0], hit[1].index, false, hit[1][0], `a hand-rolled contenteditable editor with no input handling for markdown: "## ", "- ", "1. ", "[] ", "> " and \`\`\` stay literal. The runtime's shortcuts() converts the block in place, eases the text into its new size and undoes with one Backspace.`);
  if ((hit = first(/StarterKit\.configure\(\s*\{[\s\S]{0,400}?\b(heading|bulletList|orderedList|codeBlock|blockquote)\s*:\s*false/)))
    add('shortcuts', hit[0], hit[1].index, false, hit[1][0], `${hit[1][1]} is turned off in StarterKit, and its input rule with it. If the block type is meant to exist, add the extension back; if not, ignore this.`);
}

// 5. mention-aria: chips the caret walks into, or that read as nothing
if (on('mention-aria')) for (const f of files.filter(f => !f.style && /mention/i.test(f.src))) {
  for (const m of f.src.matchAll(/<(span|a|button|div)\b[^>]*?(?:class|className)\s*=\s*\{?\s*["'`][^"'`]*\bmention\w*[^"'`]*["'`]/g)) {
    const t = tagAt(f.src, m.index), body = inner(f.src, t, 800);
    if (/aria-label|ariaLabel|title=/.test(t.attrs)) continue;
    const text = body.replace(/<img\b[^>]*>/g, '').replace(/<[^>]+>/g, '').replace(/\{\s*\}/g, '').trim();
    if (!text && /<img\b|Avatar/.test(body))
      add('mention-aria', f, m.index, true, f.src.slice(m.index, t.end), `a mention that renders only an avatar: a screen reader (and a copy, and a search) gets nothing. Keep the name as the chip's text ("@Mira Sol" or "Mira Sol" with the avatar's alt=""), or give it aria-label.`);
  }
  const inserts = /insertHTML|innerHTML\s*[+]?=|insertAdjacentHTML|pasteHTML|dangerouslySetInnerHTML/.test(f.src);
  for (const m of f.src.matchAll(/(['"`])<(span|a)\b[^>]*class=\\?["'][^"']*\bmention[^"']*\\?["'][^>]*>/g))
    if (inserts && !/contenteditable\s*=\s*\\?["']false/i.test(m[0]))
      add('mention-aria', f, m.index, true, m[0], `a mention chip inserted as HTML without contenteditable="false": the caret can walk into it and split or edit the name, and Backspace deletes it one letter at a time. Make it atomic (contenteditable="false", or an inline atom node in ProseMirror/Tiptap, a DecoratorNode in Lexical, a void inline in Slate).`);
  for (const m of f.src.matchAll(/createElement\(\s*['"](span|a)['"]\s*\)([\s\S]{0,500})/g)) {
    if (!/mention/i.test(m[2].slice(0, 200))) continue;
    if (!/contentEditable\s*=\s*["']?false|setAttribute\(\s*['"]contenteditable['"]\s*,\s*['"]false/i.test(m[2]))
      add('mention-aria', f, m.index, false, m[0].slice(0, 80), `a mention element made in script with no contentEditable = "false": check that the caret can't enter it and that Backspace removes it whole.`);
  }
}

// 6. placeholder: placeholders that can't work, or that show on every empty line
if (on('placeholder')) {
  for (const f of files.filter(f => !f.style)) {
    for (const m of f.src.matchAll(/<(\w+)\b[^>]*?\bcontent[eE]ditable\b/g)) {
      const t = tagAt(f.src, m.index);
      if (/(?:^|\s)placeholder\s*=/.test(t.attrs) && !/data-placeholder|aria-placeholder/.test(t.attrs) && !/^(Editable|EditorContent|ContentEditable|RichText\w*|\w*Editor)$/.test(t.name))
        add('placeholder', f, m.index, true, f.src.slice(m.index, Math.min(t.end, m.index + 120)), `placeholder="…" does nothing on a contenteditable element (it's an <input> attribute). Put the text in data-placeholder, draw it with ::before/::after { content: attr(data-placeholder); position: absolute; pointer-events: none }, and give the editor aria-placeholder.`);
    }
  }
  for (const f of files) {
    for (const r of cssOf(f)) {
      if (!/::?(before|after)/.test(r.sel) || !/content\s*:\s*attr\(\s*data-placeholder|content\s*:\s*["'][^"']{6,}/.test(r.body)) continue;
      if (!/:empty|is-empty|is-editor-empty|data-placeholder|placeholder/.test(r.sel)) continue;
      if (!/pointer-events\s*:\s*none/.test(r.body))
        add('placeholder', f, r.at, false, r.sel, `the placeholder pseudo-element takes clicks: clicking on its text can put the caret after it or select it. Add pointer-events: none.`);
      if (!/position\s*:\s*absolute|float\s*:\s*left/.test(r.body) && /:empty|is-empty/.test(r.sel))
        add('placeholder', f, r.at, false, r.sel, `an in-flow placeholder pseudo-element: in Chrome and Safari the caret is drawn after the placeholder text instead of at the start of the line. Position it absolutely (or float: left with height: 0, as Tiptap does).`);
      if (/^[^,]*\b(p|div|\.ProseMirror\s+p|\[data-block\])\s*:empty\s*::?(before|after)/.test(r.sel) && !/focus|is-editor-empty|first-child|only-child|has-focus|data-focus|is-focused/.test(r.sel))
        add('placeholder', f, r.at, false, r.sel, `every empty paragraph shows the placeholder, so a document with three blank lines says "Type '/' for commands" three times. Show it only on the empty block that holds the caret (.has-focus, the runtime's placeholders()), and on the first block of an empty document.`);
    }
  }
}

// 7. drag-handle: handles with no name, and blocks that can't move without a mouse
if (on('drag-handle')) for (const f of files.filter(f => !f.style && editorPkgs.has(pkgOf(f.file)))) {
  for (const m of f.src.matchAll(/<(\w+)\b[^>]*?(?:draggable(?:\s*=\s*["'{]?\s*true)?\b|data-drag-handle)[^>]*>/g)) {
    const t = tagAt(f.src, m.index), cls = (classes(t.attrs) + ' ' + t.attrs).replace(/\bdraggable\b(\s*=\s*(\{[^}]*\}|"[^"]*"|'[^']*'))?|onDrag\w*\s*=\s*\{[^}]*\}|\bdata-drag\w*/g, ' ');
    if (/^(img|video|audio|embed|iframe|picture|source)$/i.test(t.name) || !/\bdraggable\b|data-drag-handle/.test(t.attrs)) continue;
    if (/\\n/.test(f.src.slice(f.src.lastIndexOf('\n', m.index), m.index))) continue;     // inside a string of docs
    if (!/handle|grip|drag/i.test(cls) && !/data-drag-handle/.test(t.attrs)) continue;
    if (/aria-label|ariaLabel|title=|aria-labelledby|\blabel=/.test(t.attrs)) continue;
    const words = inner(f.src, t, 600).replace(/<[^>]+>/g, '').replace(/[⋮⠿:·•\s]|&[#\w]+;/g, '');
    add('drag-handle', f, m.index, /^(div|span)$/i.test(t.name) && !words, f.src.slice(m.index, Math.min(t.end, m.index + 110)), `a drag handle with no accessible name${/^(div|span)$/i.test(t.name) ? ' that isn\'t a button' : ''}: it's a six-dot glyph to a screen reader and unreachable by keyboard. Make it a <button aria-label="Drag to move, click for options"> and offer the same move from the keyboard (⌘/Ctrl+Shift+↑/↓).`);
  }
}
if (on('drag-handle')) for (const p of editorPkgs) {
  const txt = pkgText.get(p) ?? '';
  if (!/drag-?handle|dragHandle|DragHandle|GlobalDragHandle|SideMenu/i.test(txt)) continue;
  if (/(shiftKey|Shift)[\s\S]{0,80}(ArrowUp|ArrowDown)|(ArrowUp|ArrowDown)[\s\S]{0,80}shiftKey|Mod-Shift-(Up|Down)|moveBlock|moveNode(Up|Down)|SideMenu|editor-craft/.test(txt)) continue;
  const f = files.find(f => pkgOf(f.file) === p && /drag-?handle|dragHandle|DragHandle/i.test(f.src));
  if (f) { const m = f.src.match(/drag-?handle|dragHandle|DragHandle/i); add('drag-handle', f, m.index, false, m[0], `blocks move by dragging only: nothing moves the current block from the keyboard. Add ⌘/Ctrl+Shift+↑/↓ (Notion) or Alt+Shift+↑/↓ to move it, with the same glide and an announcement.`); }
}

// 8. paste: the clipboard's HTML dropped in as it is
if (on('paste')) for (const f of editorFiles) {
  for (const m of f.src.matchAll(/getData\(\s*['"]text\/html['"]\s*\)/g)) {
    const after = f.src.slice(m.index, m.index + 700);
    if (/innerHTML\s*[+]?=|insertHTML|dangerouslySetInnerHTML|insertAdjacentHTML/.test(after) && !/sanitiz|DOMPurify|purify|clean\w*\(|parseFromString|transformPasted|allowedTags/i.test(f.src))
      add('paste', f, m.index, true, after.slice(0, 80), `pasted HTML goes into the document unsanitised: scripts, event handlers, other sites' styles, fonts and tracking pixels come with it. Parse it (DOMParser), keep only the marks and blocks the editor supports, and sanitise (DOMPurify) before inserting.`);
  }
  const m = f.src.match(/linkOnPaste\s*:\s*false/);
  if (m) add('paste', f, m.index, false, m[0], `pasting a URL over selected text replaces the text with the URL instead of linking it (linkOnPaste is off). Every editor people know links the selection; turn it back on unless there's a reason.`);
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const libs = [...new Set(editorFiles.flatMap(f => [/@tiptap\//.test(f.src) && 'Tiptap', /@lexical\/|from ['"]lexical/.test(f.src) && 'Lexical', /slate-react/.test(f.src) && 'Slate',
  /prosemirror-view/.test(f.src) && 'ProseMirror', /\bquill\b/i.test(f.src) && 'Quill', /draft-js/.test(f.src) && 'Draft.js', /@blocknote\//.test(f.src) && 'BlockNote'].filter(Boolean)))];
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, editors: editorFiles.length, libraries: libs, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${editorFiles.length} with editor code.  libraries: ${libs.length ? libs.join(', ') : 'none (hand-rolled contenteditable or no editor)'}\n`);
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
