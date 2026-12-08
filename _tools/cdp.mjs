// 通过 CDP 操作已经打开的 Edge/WebView2 页面：eval 执行表达式、shot 截图。
// 用法: node _tools/cdp.mjs <port> eval "<expr>"  |  node _tools/cdp.mjs <port> shot <out.png> [expr]
import fs from 'node:fs';

const [port, cmd, ...rest] = process.argv.slice(2);
if (!port || !cmd) {
  console.error('usage: cdp.mjs <port> eval|shot ...');
  process.exit(2);
}

const list = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
const pages = list.filter((t) => t.type === 'page' && !t.url.startsWith('devtools://'));
if (!pages.length) {
  console.error('no page');
  process.exit(1);
}
// 优先连 http 页面：无头 Edge 会常驻 edge://sync-confirmation-dialog 之类的内部页，
// 选最后一个往往连错目标。
const target =
  pages.filter((t) => t.url.startsWith('http')).slice(-1)[0] ||
  pages[pages.length - 1];

const ws = new WebSocket(target.webSocketDebuggerUrl);
let id = 0;
const pending = new Map();
ws.addEventListener('message', (ev) => {
  const msg = JSON.parse(ev.data);
  if (msg.id && pending.has(msg.id)) {
    pending.get(msg.id)(msg);
    pending.delete(msg.id);
  }
});
const send = (method, params = {}) =>
  new Promise((res, rej) => {
    const mid = ++id;
    pending.set(mid, (m) => (m.error ? rej(new Error(JSON.stringify(m.error))) : res(m.result)));
    ws.send(JSON.stringify({ id: mid, method, params }));
  });

await new Promise((r) => ws.addEventListener('open', r));

const evaluate = async (expr) => {
  const r = await send('Runtime.evaluate', {
    expression: expr,
    returnByValue: true,
    awaitPromise: true,
    userGesture: true,
  });
  if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails).slice(0, 400));
  return r.result.value;
};

if (cmd === 'errors') {
  const errs = [];
  ws.addEventListener('message', (ev) => {
    const m = JSON.parse(ev.data);
    if (m.method === 'Runtime.exceptionThrown') {
      const d = m.params.exceptionDetails;
      errs.push((d.exception && (d.exception.description || d.exception.value)) || d.text);
    }
    if (m.method === 'Log.entryAdded' && m.params.entry.level === 'error') {
      errs.push('log: ' + m.params.entry.text);
    }
  });
  await send('Runtime.enable');
  await send('Log.enable');
  await send('Page.enable');
  await send('Page.reload', { ignoreCache: true });
  await new Promise((r) => setTimeout(r, 5000));
  console.log(errs.length ? errs.join('\n---\n').slice(0, 2000) : 'no errors');
} else if (cmd === 'front') {
  await send('Page.bringToFront');
  await new Promise((r) => setTimeout(r, 400));
  console.log(JSON.stringify(await evaluate('document.visibilityState')));
} else if (cmd === 'eval') {
  console.log(JSON.stringify(await evaluate(rest[0])));
} else if (cmd === 'shot') {
  const out = rest[0];
  if (rest[1]) await evaluate(rest[1]);
  await new Promise((r) => setTimeout(r, 600));
  const { data } = await send('Page.captureScreenshot', { format: 'png' });
  fs.writeFileSync(out, Buffer.from(data, 'base64'));
  console.log('saved', out);
} else if (cmd === 'url') {
  console.log(target.url);
}
ws.close();
