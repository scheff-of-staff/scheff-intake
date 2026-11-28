#!/usr/bin/env node
// Parity goldens for the intake handlers: run the n8n workflows' own
// JavaScript (capture_email "Build Capture Text", research_intake
// "Parse + Create Project") over synthetic Gmail messages and record
// what they derived. The Go handlers must send the same.
//
//   node gen.js <scheffofstaff>/workflows <out dir>
//
// Writes:
//   messages.json  each fixture as Gmail returns it (format=full) and
//                  decoded (headers, snippet, first text/plain and
//                  text/html part with data), for the transport's tests
//   capture.json   [{id, text}]       what capture_email posted
//   research.json  [{id, title, request, level, budget_usd, seeds,
//                    validate}]        what research_intake parsed
//
// All fixture content is synthetic.
'use strict';
const fs = require('fs');
const os = require('os');
const path = require('path');

const [wfDir, outDir] = process.argv.slice(2);
if (!wfDir || !outDir) { console.error('usage: gen.js <workflows dir> <out dir>'); process.exit(2); }

function nodeCode(file, name) {
  const p = path.join(wfDir, file);
  if (!fs.existsSync(p)) return null;
  const w = JSON.parse(fs.readFileSync(p, 'utf8'));
  const n = w.nodes.find(n => n.name === name);
  if (!n) throw new Error(file + ': no node ' + name);
  return n.parameters.jsCode;
}

const b64url = s => Buffer.from(s, 'utf8').toString('base64').replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const part = (mimeType, text) => ({ mimeType, body: { size: Buffer.byteLength(text), data: b64url(text) } });
const H = (name, value) => ({ name, value });

// ── fixtures ────────────────────────────────────────────────────────
const longSnippet = 'Notes on the garden plan. '.repeat(69) + 'x\u{1F331}tail'; // emoji straddles 1800
const CAPTURE = [
  { id: 'c-basic', headers: [H('From', 'Ann Example <ann@example.org>'), H('Subject', 'Call the plumber'), H('Date', 'Sat, 21 Nov 2026 09:00:00 +0000')],
    snippet: 'Tomorrow at 9, ask about the leak under the sink &amp; the valve.' },
  { id: 'c-nosubject', headers: [H('From', 'ann@example.org')], snippet: 'Remember the library books.' },
  { id: 'c-onlysnippet', headers: [], snippet: '  just a thought  ' },
  { id: 'c-empty', headers: [H('Date', 'Sat, 21 Nov 2026 09:00:00 +0000')], snippet: '' },
  { id: 'c-case', headers: [H('from', '"Bo, the Builder" <bo@example.net>'), H('SUBJECT', '  Re: quote  ')], snippet: 'See attached.' },
  { id: 'c-long', headers: [H('From', 'Long Name '.repeat(25) + '<l@example.org>'), H('Subject', 'S'.repeat(199) + '\u{1F600}more')], snippet: longSnippet },
];

const longBody = 'Look into this carefully. '.repeat(160) + '\u{1F4DA} end'; // > 4000, emoji near the cut
const manyURLs = Array.from({ length: 25 }, (_, i) => 'https://example.org/paper-' + i).join('\n');
const RESEARCH = [
  { id: 'r-plain', headers: [H('From', 'Ann Example <ann@example.org>'), H('Subject', 'Fwd: Re: [Deep] Home battery storage economics')],
    payload: { mimeType: 'multipart/alternative', parts: [
      part('text/plain', 'What does a home battery pay back in a cold climate?\n\nbudget: $12.5\nValidate: no\n\nStart with https://example.org/a, https://example.org/b) and https://example.org/a.\nAlso (https://example.com/x,y?q=1).\n'),
      part('text/html', '<p>ignored because plain exists</p>') ] } },
  { id: 'r-html', headers: [H('From', 'ann@example.org'), H('Subject', '[brief] Heat pumps')],
    payload: { mimeType: 'multipart/alternative', parts: [
      { mimeType: 'text/plain', body: { size: 0 } },
      part('text/html', '<html><head><style>p{color:red}</style><script>alert(1)</script></head><body><p>Compare&nbsp;heat pumps &amp; furnaces.</p><p>Budget: 2</p><a href="https://example.org/hp">https://example.org/hp</a> &lt;b&gt; &quot;q&quot; &#39;s</body></html>') ] } },
  { id: 'r-nosubject', headers: [H('From', 'ann@example.org')],
    payload: { mimeType: 'text/plain', body: { size: 20, data: b64url('Short request body.') } } },
  { id: 'r-badbudget', headers: [H('Subject', 'RE: [STANDARD]  Rust vs Go for CLIs ')],
    payload: { mimeType: 'text/plain', body: { size: 1, data: b64url('  budget: 500\nvalidation: off\nWhich is better for small tools?') } } },
  { id: 'r-zerobudget', headers: [H('Subject', 'Budget zero')],
    payload: { mimeType: 'text/plain', body: { size: 1, data: b64url('budget: 0\nKeep defaults.') } } },
  { id: 'r-seeds', headers: [H('Subject', 'Many seeds')],
    payload: { mimeType: 'text/plain', body: { size: 1, data: b64url('Read these:\n' + manyURLs) } } },
  { id: 'r-long', headers: [H('Subject', 'T'.repeat(98) + '\u{1F600}x')],
    payload: { mimeType: 'text/plain', body: { size: 1, data: b64url(longBody) } } },
  { id: 'r-nested', headers: [H('Subject', 'Nested parts')],
    payload: { mimeType: 'multipart/mixed', parts: [
      { mimeType: 'multipart/alternative', parts: [ part('text/html', '<b>html first</b>'), part('text/plain', 'plain second\nhttps://example.org/n') ] },
      { mimeType: 'application/pdf', filename: 'x.pdf', body: { attachmentId: 'att1', size: 10 } } ] } },
  { id: 'r-empty', headers: [H('Subject', '[deep]')], payload: { mimeType: 'text/plain', body: { size: 0 } } },
  { id: 'r-crlf', headers: [H('Subject', 'CRLF body')],
    payload: { mimeType: 'text/plain', body: { size: 1, data: b64url('Line one\r\nbudget: 4\r\nvalidate: off\r\n\r\nSee https://example.org/c.\r\nLast line\r\n') } } },
  { id: 'r-seps', headers: [H('Subject', 'Line separators')],
    payload: { mimeType: 'text/plain', body: { size: 1, data: b64url('Intro\u2028budget: 7 dollars\u2029Validation: no thanks\rOld mac line\n  Budget : $ 9\nend') } } },
];

// ── decode as the workflows did: first text/plain and text/html part
// (depth-first, the payload itself first) that has data ─────────────
function decoded(m) {
  const parts = [];
  (function walk(p) { if (!p) return; parts.push(p); (p.parts || []).forEach(walk); })(m.payload);
  const first = t => parts.find(p => p.mimeType === t && p.body && p.body.data);
  const dec = p => p ? Buffer.from(p.body.data.replace(/-/g, '+').replace(/_/g, '/'), 'base64').toString('utf8') : '';
  return { id: m.id, headers: m.payload.headers, snippet: m.snippet || '', text_plain: dec(first('text/plain')), text_html: dec(first('text/html')) };
}

function gmail(m) {
  const payload = Object.assign({}, m.payload || { mimeType: 'text/plain', body: { size: 0 } });
  payload.headers = m.headers;
  return { id: m.id, threadId: 't-' + m.id, labelIds: ['Label_1'], snippet: m.snippet || '', payload };
}

async function run(code, items) {
  const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
  const fn = new AsyncFunction('$input', '$json', 'require', code);
  const input = { first: () => ({ json: items[0] }), all: () => items.map(json => ({ json })) };
  return fn(input, items[0], require);
}

(async () => {
  const all = CAPTURE.concat(RESEARCH);
  fs.mkdirSync(outDir, { recursive: true });
  fs.writeFileSync(path.join(outDir, 'messages.json'),
    JSON.stringify(all.map(m => ({ gmail: gmail(m), decoded: decoded(gmail(m)) })), null, 2) + '\n');

  const cap = nodeCode('capture_email.json', 'Build Capture Text');
  if (cap) {
    const out = [];
    for (const m of CAPTURE) out.push(...(await run(cap, [gmail(m)])).map(r => r.json));
    fs.writeFileSync(path.join(outDir, 'capture.json'), JSON.stringify(out, null, 2) + '\n');
  } else console.error('capture_email.json missing: capture.json kept');

  let res = nodeCode('research_intake.json', 'Parse + Create Project');
  if (res) {
    const write = "fs.writeFileSync(path.join(PROJECTS_DIR, slug + '.md'), content);";
    if (!res.includes(write)) throw new Error('research: write line not found');
    res = res.replace(write, 'globalThis.__captured.push({ id: msg.id, title, request: directive, level, budget_usd: budget, seeds, validate });\n' + write);
    const vault = fs.mkdtempSync(path.join(os.tmpdir(), 'intake-parity-'));
    res = res.split('/vault/ScheffVault').join(vault);
    globalThis.__captured = [];
    await run(res, RESEARCH.map(gmail));
    fs.writeFileSync(path.join(outDir, 'research.json'), JSON.stringify(globalThis.__captured, null, 2) + '\n');
    fs.rmSync(vault, { recursive: true });
  } else console.error('research_intake.json missing: research.json kept');
})().catch(e => { console.error(e); process.exit(1); });
